package gateway

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/miekg/dns"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

const version = "0.3.0"
const reasonOwnerBusy = "owner_busy"

type metrics struct {
	registry                                                         *prometheus.Registry
	requests, updates, tsigFailures, rejected, headers, kubeRequests *prometheus.CounterVec
	duration, kubeDuration                                           *prometheus.HistogramVec
	inflight                                                         prometheus.Gauge
	conflicts, retries, responseErrors, invalidPackets               prometheus.Counter
}

func newMetrics() *metrics {
	r := prometheus.NewRegistry()
	cv := func(name, help string, labels ...string) *prometheus.CounterVec {
		c := prometheus.NewCounterVec(prometheus.CounterOpts{Name: name, Help: help}, labels)
		r.MustRegister(c)
		return c
	}
	counter := func(name, help string) prometheus.Counter {
		c := prometheus.NewCounter(prometheus.CounterOpts{Name: name, Help: help})
		r.MustRegister(c)
		return c
	}
	hv := func(name, help string, labels ...string) *prometheus.HistogramVec {
		h := prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: name, Help: help,
			Buckets: []float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 2, 3, 5},
		}, labels)
		r.MustRegister(h)
		return h
	}
	m := &metrics{
		registry: r,
		requests: cv("gateway_dns_requests_total", "DNS requests reaching the handler.", "transport", "rcode"),
		updates: cv("gateway_dns_updates_total",
			"Validated update batches by operation and result.", "operation", "result"),
		tsigFailures: cv("gateway_tsig_failures_total", "Rejected TSIG authentication attempts.", "reason"),
		rejected: cv("gateway_rejected_requests_total",
			"Requests rejected by validation, owner policy or overload.", "reason"),
		headers: cv("gateway_dns_header_rejections_total",
			"DNS headers rejected or ignored before the handler.", "reason"),
		kubeRequests: cv("gateway_kubernetes_requests_total", "Individual Kubernetes API calls.", "verb", "result"),
		duration: hv("gateway_dns_request_duration_seconds",
			"DNS handler duration including response write.", "transport"),
		kubeDuration: hv("gateway_kubernetes_request_duration_seconds", "Kubernetes API call duration.", "verb"),
		conflicts:    counter("gateway_kubernetes_conflicts_total", "Conflict or already-exists API responses."),
		retries: counter("gateway_kubernetes_retries_total",
			"Retry attempts scheduled after concurrent changes."),
		invalidPackets: counter("gateway_dns_invalid_packets_total", "DNS packets that failed library parsing."),
		responseErrors: counter("gateway_dns_response_errors_total", "DNS response write failures."),
		inflight: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "gateway_inflight_requests", Help: "Active DNS handlers.",
		}),
	}
	m.rejected.WithLabelValues(reasonOwnerBusy)
	build := prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "gateway_build_info", Help: "Gateway build version.",
	}, []string{"version"})
	build.WithLabelValues(version).Set(1)
	r.MustRegister(m.inflight, build, collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return m
}

func (m *metrics) handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

func (m *metrics) acceptHeader(h dns.Header) dns.MsgAcceptAction {
	a := acceptUpdate(h)
	switch a {
	case dns.MsgIgnore:
		m.headers.WithLabelValues("response").Inc()
	case dns.MsgRejectNotImplemented:
		m.headers.WithLabelValues("unsupported_opcode").Inc()
	case dns.MsgReject:
		m.headers.WithLabelValues("invalid_header").Inc()
	}
	return a
}

func (m *metrics) invalidPacket(_ []byte, _ error) {
	m.invalidPackets.Inc()
	slog.Debug("dns_invalid_packet", "reason", "parse_error")
}

func rcodeName(code int) string {
	if s, ok := dns.RcodeToString[code]; ok {
		return s
	}
	return "OTHER"
}

func (m *metrics) observeDNS(transport string, code int, result, op, reason string, elapsed time.Duration) {
	m.requests.WithLabelValues(transport, rcodeName(code)).Inc()
	m.duration.WithLabelValues(transport).Observe(elapsed.Seconds())
	if op != labelNone {
		m.updates.WithLabelValues(op, result).Inc()
	}
	if strings.HasPrefix(reason, "tsig_") {
		m.tsigFailures.WithLabelValues(reason).Inc()
	}
	if result == "rejected" || reason == "overloaded" || reason == reasonOwnerBusy {
		m.rejected.WithLabelValues(reason).Inc()
	}
}

func apiResult(err error) string {
	switch {
	case err == nil:
		return resultSuccess
	case errors.Is(err, errOwnerBusy):
		return reasonOwnerBusy
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded), apierrors.IsTimeout(err), apierrors.IsServerTimeout(err):
		return "timeout"
	case apierrors.IsConflict(err):
		return "conflict"
	case apierrors.IsAlreadyExists(err):
		return "already_exists"
	case apierrors.IsNotFound(err):
		return "not_found"
	case apierrors.IsForbidden(err):
		return "forbidden"
	case apierrors.IsUnauthorized(err):
		return "unauthorized"
	case apierrors.IsTooManyRequests(err):
		return "throttled"
	default:
		return resultError
	}
}
