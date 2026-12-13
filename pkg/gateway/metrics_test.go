package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

type captureWriter struct {
	dns.ResponseWriter
	reply               *dns.Msg
	tsigErr, errorWrite error
}

func (w *captureWriter) RemoteAddr() net.Addr {
	return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12345}
}

func (w *captureWriter) TsigStatus() error         { return w.tsigErr }
func (w *captureWriter) WriteMsg(m *dns.Msg) error { w.reply = m; return w.errorWrite }

type errorStore struct{ err error }

func (s errorStore) apply(context.Context, string, []operation) error { return s.err }
func TestHandlerOutcomesAndLogs(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	defer slog.SetDefault(old)
	met := newMetrics()
	g := &gateway{
		zone: zone, key: key, owners: map[string]bool{owner: true},
		store: &memoryStore{}, slots: make(chan struct{}, 1), metrics: met,
	}
	signed := func() *dns.Msg {
		m := update(owner, token(1), true)
		m.SetTsig(key, dns.HmacSHA256, 300, time.Now().Unix())
		return m
	}
	call := func(m *dns.Msg, w *captureWriter, code int) {
		t.Helper()
		g.ServeDNS(w, m)
		if w.reply == nil || w.reply.Rcode != code {
			t.Fatal("unexpected rcode")
		}
	}
	call(signed(), &captureWriter{}, dns.RcodeSuccess)
	call(update(owner, token(1), true), &captureWriter{}, dns.RcodeNotAuth)
	call(signed(), &captureWriter{tsigErr: errors.New("SECRET ERROR")}, dns.RcodeNotAuth)
	m := signed()
	m.IsTsig().Hdr.Name = "wrong-key."
	call(m, &captureWriter{}, dns.RcodeNotAuth)
	m = signed()
	m.IsTsig().Algorithm = dns.HmacSHA512
	call(m, &captureWriter{}, dns.RcodeNotAuth)
	m = signed()
	m.IsTsig().Fudge = 301
	call(m, &captureWriter{}, dns.RcodeNotAuth)
	m = signed()
	m.Ns[0].Header().Name = "_acme-challenge.other.test.example."
	call(m, &captureWriter{}, dns.RcodeRefused)
	q := new(dns.Msg)
	q.SetQuestion(owner, dns.TypeTXT)
	call(q, &captureWriter{}, dns.RcodeNotImplemented)
	g.slots <- struct{}{}
	call(signed(), &captureWriter{}, dns.RcodeServerFailure)
	<-g.slots
	g.store = errorStore{errOwnerBusy}
	call(signed(), &captureWriter{}, dns.RcodeServerFailure)
	g.store = errorStore{context.DeadlineExceeded}
	call(signed(), &captureWriter{errorWrite: errors.New("SECRET WRITE")}, dns.RcodeServerFailure)
	if testutil.ToFloat64(met.updates.WithLabelValues("add", "success")) != 1 ||
		testutil.ToFloat64(met.tsigFailures.WithLabelValues("tsig_missing")) != 1 ||
		testutil.ToFloat64(met.inflight) != 0 ||
		testutil.ToFloat64(met.responseErrors) != 1 ||
		testutil.ToFloat64(met.rejected.WithLabelValues(reasonOwnerBusy)) != 1 ||
		testutil.ToFloat64(met.rejected.WithLabelValues("overloaded")) != 1 {
		t.Fatal("metrics mismatch")
	}
	if strings.Contains(buf.String(), token(1)) ||
		strings.Contains(buf.String(), "SECRET") ||
		strings.Contains(buf.String(), owner) ||
		strings.Contains(buf.String(), "wrong-key.") {
		t.Fatal("sensitive log fields leaked")
	}
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var event map[string]any
		if json.Unmarshal([]byte(line), &event) != nil || event["msg"] == nil {
			t.Fatal("invalid JSON log")
		}
	}
	rec := httptest.NewRecorder()
	met.handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	for _, name := range []string{
		"gateway_dns_requests_total", "gateway_dns_request_duration_seconds_bucket",
		"gateway_tsig_failures_total", "gateway_build_info", "go_goroutines",
	} {
		if !strings.Contains(rec.Body.String(), name) {
			t.Fatal("missing metric", name)
		}
	}
}

func TestHeaderGate(t *testing.T) {
	m := newMetrics()
	h := dns.Header{Bits: uint16(dns.OpcodeUpdate << 11), Qdcount: 1, Nscount: 1}
	if m.acceptHeader(h) != dns.MsgAccept {
		t.Fatal("update rejected")
	}
	h.Bits = 0
	if m.acceptHeader(h) != dns.MsgRejectNotImplemented {
		t.Fatal("query accepted")
	}
	h.Bits = uint16(dns.OpcodeUpdate << 11)
	h.Nscount = 17
	if m.acceptHeader(h) != dns.MsgReject {
		t.Fatal("oversized batch accepted")
	}
	h.Bits = 0x8000
	if m.acceptHeader(h) != dns.MsgIgnore {
		t.Fatal("response not ignored")
	}
	if testutil.ToFloat64(m.headers.WithLabelValues("unsupported_opcode")) != 1 {
		t.Fatal("header metrics")
	}
}

func TestValidationEdges(t *testing.T) {
	g := gateway{zone: zone, owners: map[string]bool{owner: true}}
	for _, tc := range []struct {
		name   string
		change func(*dns.Msg)
		code   int
	}{
		{"qr", func(m *dns.Msg) { m.Response = true }, dns.RcodeFormatError},
		{"question", func(m *dns.Msg) { m.Question = nil }, dns.RcodeFormatError},
		{"zone type", func(m *dns.Msg) { m.Question[0].Qtype = dns.TypeTXT }, dns.RcodeFormatError},
		{"zone class", func(m *dns.Msg) { m.Question[0].Qclass = dns.ClassANY }, dns.RcodeFormatError},
		{"prerequisite", func(m *dns.Msg) { m.Answer = m.Ns }, dns.RcodeNotImplemented},
		{"empty", func(m *dns.Msg) { m.Ns = nil }, dns.RcodeFormatError},
		{"ttl", func(m *dns.Msg) { m.Ns[0].Header().Ttl = 10 }, dns.RcodeRefused},
		{"delete ttl", func(m *dns.Msg) { m.Ns[0].Header().Class = dns.ClassNONE }, dns.RcodeFormatError},
		{"A", func(m *dns.Msg) {
			m.Ns[0] = &dns.A{Hdr: dns.RR_Header{Name: owner, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}}
		}, dns.RcodeRefused},
		{"multiple strings", func(m *dns.Msg) {
			m.Ns[0].(*dns.TXT).Txt = append(m.Ns[0].(*dns.TXT).Txt, "x")
		}, dns.RcodeRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := update(owner, token(1), true)
			tc.change(m)
			_, _, code := g.validate(m)
			if code != tc.code {
				t.Fatalf("got %d want %d", code, tc.code)
			}
		})
	}
}

func TestInvalidPacketMetric(t *testing.T) {
	m := newMetrics()
	m.invalidPacket([]byte("do not log"), errors.New("malformed"))
	if testutil.ToFloat64(m.invalidPackets) != 1 {
		t.Fatal("invalid packet metric")
	}
}
