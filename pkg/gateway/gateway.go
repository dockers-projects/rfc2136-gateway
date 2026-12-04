// Package gateway adapts the cert-manager DNS-01 UPDATE operations to
// Kubernetes DNSEndpoint resources. It is not an authoritative DNS server.
package gateway

import (
	"context"
	"encoding/base64"
	"log/slog"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
)

const (
	labelNone     = "none"
	resultSuccess = "success"
	resultError   = "error"
)

var tokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

type requestIDKey struct{}

type operation struct {
	add   bool
	value string
}

type store interface {
	apply(context.Context, string, []operation) error
}

type gateway struct {
	zone, key string
	owners    map[string]bool
	store     store
	metrics   *metrics
	slots     chan struct{}
	sequence  atomic.Uint64
}

func canonical(s string) string {
	return strings.ToLower(dns.Fqdn(strings.TrimSpace(s)))
}
func within(name, zone string) bool {
	return dns.IsSubDomain(zone, name)
}

// Only the specific UPDATE subset emitted by cert-manager is accepted.
func (g *gateway) validate(m *dns.Msg) (string, []operation, int) {
	if m.Opcode != dns.OpcodeUpdate {
		return "", nil, dns.RcodeNotImplemented
	}
	if m.Response || len(m.Question) != 1 {
		return "", nil, dns.RcodeFormatError
	}
	q := m.Question[0]
	if q.Qtype != dns.TypeSOA || q.Qclass != dns.ClassINET {
		return "", nil, dns.RcodeFormatError
	}
	if canonical(q.Name) != g.zone {
		return "", nil, dns.RcodeNotAuth
	}
	if len(m.Answer) != 0 {
		return "", nil, dns.RcodeNotImplemented
	} // prerequisites unsupported
	if len(m.Ns) == 0 || len(m.Ns) > 16 {
		return "", nil, dns.RcodeFormatError
	}
	var owner string
	var ops []operation
	for _, rr := range m.Ns {
		h := rr.Header()
		name := canonical(h.Name)
		if !within(name, g.zone) {
			return "", nil, dns.RcodeNotZone
		}
		if !g.owners[name] {
			return "", nil, dns.RcodeRefused
		}
		if owner != "" && owner != name {
			return "", nil, dns.RcodeNotImplemented
		}
		owner = name
		txt, ok := rr.(*dns.TXT)
		if !ok || h.Rrtype != dns.TypeTXT || len(txt.Txt) != 1 {
			return "", nil, dns.RcodeRefused
		}
		v := txt.Txt[0]
		decoded, e := base64.RawURLEncoding.Strict().DecodeString(v)
		if !tokenPattern.MatchString(v) || e != nil || len(decoded) != 32 {
			return "", nil, dns.RcodeRefused
		}
		switch h.Class {
		case dns.ClassINET:
			if h.Ttl != 60 {
				return "", nil, dns.RcodeRefused
			}
			ops = append(ops, operation{true, v})
		case dns.ClassNONE:
			if h.Ttl != 0 {
				return "", nil, dns.RcodeFormatError
			}
			ops = append(ops, operation{false, v})
		default:
			return "", nil, dns.RcodeRefused // no whole-RRset removal
		}
	}
	return owner, ops, dns.RcodeSuccess
}

// Allow only bounded UPDATE packets; all QUERY opcodes are rejected.
func acceptUpdate(h dns.Header) dns.MsgAcceptAction {
	if h.Bits&0x8000 != 0 {
		return dns.MsgIgnore
	}
	if int((h.Bits>>11)&15) != dns.OpcodeUpdate {
		return dns.MsgRejectNotImplemented
	}
	if h.Qdcount != 1 || h.Ancount != 0 || h.Arcount > 2 || h.Nscount < 1 || h.Nscount > 16 {
		return dns.MsgReject
	}
	return dns.MsgAccept
}

func (g *gateway) ServeDNS(w dns.ResponseWriter, m *dns.Msg) {
	start := time.Now()
	requestID := g.sequence.Add(1)
	transport := "other"
	if a := w.RemoteAddr(); a != nil {
		if strings.HasPrefix(a.Network(), "udp") {
			transport = "udp"
		} else if strings.HasPrefix(a.Network(), "tcp") {
			transport = "tcp"
		}
	}
	r := new(dns.Msg)
	r.SetReply(m)
	r.RecursionAvailable = false
	r.Authoritative = false
	result, op := "rejected", labelNone
	reason := "unsupported_opcode"
	adds, deletes := 0, 0
	if g.metrics != nil {
		g.metrics.inflight.Inc()
		defer g.metrics.inflight.Dec()
	}
	defer func() {
		duration := time.Since(start)
		if g.metrics != nil {
			g.metrics.observeDNS(transport, r.Rcode, result, op, reason, duration)
		}
		level := slog.LevelInfo
		if result != resultSuccess {
			level = slog.LevelWarn
		}
		slog.Log(context.Background(), level, "dns_request",
			"request_id", requestID, "transport", transport, "rcode", rcodeName(r.Rcode),
			"operation", op, "result", result, "reason", reason,
			"adds", adds, "deletes", deletes, "duration_ms", float64(duration.Microseconds())/1000)
	}()
	ts := m.IsTsig()
	switch {
	case m.Opcode != dns.OpcodeUpdate:
		r.Rcode = dns.RcodeNotImplemented
	case ts == nil:
		r.Rcode = dns.RcodeNotAuth
		reason = "tsig_missing"
	case canonical(ts.Hdr.Name) != g.key:
		r.Rcode = dns.RcodeNotAuth
		reason = "tsig_key"
	case ts.Algorithm != dns.HmacSHA256:
		r.Rcode = dns.RcodeNotAuth
		reason = "tsig_algorithm"
	case ts.Fudge > 300 || ts.Fudge == 0:
		r.Rcode = dns.RcodeNotAuth
		reason = "tsig_fudge"
	case w.TsigStatus() != nil:
		r.Rcode = dns.RcodeNotAuth
		reason = "tsig_invalid"
	default:
		var owner string
		var ops []operation
		owner, ops, r.Rcode = g.validate(m)
		r.SetTsig(ts.Hdr.Name, dns.HmacSHA256, 300, time.Now().Unix())
		if r.Rcode != dns.RcodeSuccess {
			reason = "validation"
			break
		}
		for _, item := range ops {
			if item.add {
				adds++
			} else {
				deletes++
			}
		}
		switch {
		case adds > 0 && deletes > 0:
			op = "mixed"
		case adds > 0:
			op = "add"
		default:
			op = "delete"
		}
		select {
		case g.slots <- struct{}{}:
			func() {
				defer func() { <-g.slots }()
				ctx, cancel := context.WithTimeout(
					context.WithValue(context.Background(), requestIDKey{}, requestID), 3*time.Second,
				)
				defer cancel()
				if err := g.store.apply(ctx, owner, ops); err != nil {
					r.Rcode = dns.RcodeServerFailure
					result = resultError
					reason = apiResult(err)
				} else {
					result = resultSuccess
					reason = labelNone
				}
			}()
		default:
			r.Rcode = dns.RcodeServerFailure
			result = resultError
			reason = "overloaded"
		}
	}
	if err := w.WriteMsg(r); err != nil {
		if g.metrics != nil {
			g.metrics.responseErrors.Inc()
		}
		slog.Warn("dns_response_failed", "request_id", requestID, "transport", transport, "reason", "write_error")
	}
}
