package gateway

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/miekg/dns"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

func mustEnv(name string) string {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		fatal("missing_configuration", "variable", name)
	}
	return v
}

func fatal(event string, attrs ...any) {
	slog.Error(event, attrs...)
	os.Exit(1)
}

// Run starts the DNS listeners and the metrics endpoint.
func Run() {
	level := slog.LevelInfo
	if strings.EqualFold(os.Getenv("LOG_LEVEL"), "debug") {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level})))
	maxTxtRecordsPerOwner := 1
	if raw := strings.TrimSpace(os.Getenv("MAX_TXT_RECORDS_PER_OWNER")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxTargets {
			fatal("invalid_max_txt_records_per_owner")
		}
		maxTxtRecordsPerOwner = n
	}
	zone := canonical(mustEnv("DNS_ZONE"))
	key := canonical(mustEnv("TSIG_KEY_NAME"))
	secret := mustEnv("TSIG_SECRET")
	if b, e := base64.StdEncoding.DecodeString(secret); e != nil || len(b) < 32 {
		fatal("invalid_tsig_secret")
	}
	if _, ok := dns.IsDomainName(zone); !ok || zone == "." {
		fatal("invalid_zone")
	}
	if _, ok := dns.IsDomainName(key); !ok || key == "." {
		fatal("invalid_tsig_key_name")
	}
	owners := map[string]bool{}
	for _, s := range strings.Split(mustEnv("ALLOWED_OWNERS"), ",") {
		n := canonical(s)
		if _, ok := dns.IsDomainName(n); !ok || !within(n, zone) || !strings.HasPrefix(n, "_acme-challenge.") {
			fatal("invalid_allowed_owner")
		}
		owners[n] = true
	}
	cfg, e := rest.InClusterConfig()
	if e != nil {
		fatal("kubernetes_client_initialization_failed")
	}
	cfg.Timeout = 3 * time.Second
	client, e := dynamic.NewForConfig(cfg)
	if e != nil {
		fatal("kubernetes_client_initialization_failed")
	}
	met := newMetrics()
	g := &gateway{
		metrics: met, zone: zone, key: key, owners: owners,
		store: &kubeStore{
			resource:              client.Resource(gvr).Namespace(mustEnv("POD_NAMESPACE")),
			metrics:               met,
			maxTxtRecordsPerOwner: maxTxtRecordsPerOwner,
		},
		slots: make(chan struct{}, 16),
	}
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":1053"
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	networks := []string{"udp", "tcp"}
	var listening atomic.Int32
	started := func() {
		if int(listening.Add(1)) == len(networks) {
			slog.Info("gateway_started", "version", version, "owner_count", len(owners),
				"namespace", os.Getenv("POD_NAMESPACE"), "listen", addr,
				"max_txt_records_per_owner", maxTxtRecordsPerOwner)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		if ctx.Err() != nil || int(listening.Load()) != len(networks) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if _, err := w.Write([]byte("ok\n")); err != nil {
			slog.Debug("health_response_failed", "reason", "write_error")
		}
	})
	mux.Handle("/metrics", met.handler())
	h := &http.Server{
		Addr: ":8080", Handler: mux, ReadHeaderTimeout: 2 * time.Second,
		WriteTimeout: 3 * time.Second, IdleTimeout: 30 * time.Second,
	}
	servers := make([]*dns.Server, 0, len(networks))
	errch := make(chan error, len(networks)+1)
	for _, network := range networks {
		s := &dns.Server{
			Addr: addr, Net: network, Handler: g, NotifyStartedFunc: started,
			MsgAcceptFunc: met.acceptHeader, MsgInvalidFunc: met.invalidPacket,
			TsigSecret:  map[string]string{key: secret},
			ReadTimeout: 3 * time.Second, WriteTimeout: 3 * time.Second,
			MaxTCPQueries: 16, UDPSize: 4096,
		}
		servers = append(servers, s)
		go func() { errch <- s.ListenAndServe() }()
	}
	go func() { errch <- h.ListenAndServe() }()
	failed := false
	select {
	case <-ctx.Done():
	case err := <-errch:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			failed = true
			slog.Error("listener_stopped", "reason", "listener_error")
		}
	}
	stop()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, s := range servers {
		_ = s.ShutdownContext(shutdown)
	}
	_ = h.Shutdown(shutdown)
	slog.Info("gateway_stopped", "listener_failed", failed)
	if failed {
		os.Exit(1)
	}
}
