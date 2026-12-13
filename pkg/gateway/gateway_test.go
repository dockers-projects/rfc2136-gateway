package gateway

import (
	"context"
	"encoding/base64"
	"net"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic/fake"
)

const zone = "test.example."
const owner = "_acme-challenge.test.example."
const key = "test-key."

func token(b byte) string {
	v := make([]byte, 32)
	for i := range v {
		v[i] = b
	}
	return base64.RawURLEncoding.EncodeToString(v)
}

func update(name, value string, add bool) *dns.Msg {
	m := new(dns.Msg)
	m.SetUpdate(zone)
	rr := &dns.TXT{
		Hdr: dns.RR_Header{Name: name, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 60},
		Txt: []string{value},
	}
	if add {
		m.Insert([]dns.RR{rr})
	} else {
		m.Remove([]dns.RR{rr})
	}
	return m
}

func TestValidate(t *testing.T) {
	g := gateway{zone: zone, owners: map[string]bool{owner: true}}
	a := token(1)
	for _, tc := range []struct {
		name string
		m    *dns.Msg
		want int
	}{
		{"add", update(owner, a, true), dns.RcodeSuccess},
		{"remove", update(owner, a, false), dns.RcodeSuccess},
		{"wrong owner", update("_acme-challenge.other.test.example.", a, true), dns.RcodeRefused},
		{"outside", update("_acme-challenge.other.example.", a, true), dns.RcodeNotZone},
		{"bad token", update(owner, "abc", true), dns.RcodeRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, got := g.validate(tc.m)
			if got != tc.want {
				t.Fatalf("got %d want %d", got, tc.want)
			}
		})
	}
	m := update(owner, a, true)
	m.Ns[0].Header().Class = dns.ClassANY
	_, _, got := g.validate(m)
	if got != dns.RcodeRefused {
		t.Fatal("whole RRset removal accepted")
	}
	m = update(owner, a, true)
	m.Question[0].Name = "other.example."
	_, _, got = g.validate(m)
	if got != dns.RcodeNotAuth {
		t.Fatal("wrong zone accepted")
	}
}

func TestLifecycle(t *testing.T) {
	ctx := context.Background()
	c := fake.NewSimpleDynamicClient(runtime.NewScheme())
	s := &kubeStore{resource: c.Resource(gvr).Namespace("test")}
	a, b := token(1), token(2)
	for _, op := range []operation{{true, a}, {true, b}, {true, a}, {false, a}} {
		if e := s.apply(ctx, owner, []operation{op}); e != nil {
			t.Fatal(e)
		}
	}
	obj, e := s.resource.Get(ctx, objectName(owner), metav1.GetOptions{})
	if e != nil {
		t.Fatal(e)
	}
	vs, e := readValues(obj, owner)
	if e != nil || !reflect.DeepEqual(vs, []string{b}) {
		t.Fatalf("values %v err %v", vs, e)
	}
	if e = s.apply(ctx, owner, []operation{{false, b}}); e != nil {
		t.Fatal(e)
	}
	if _, e = s.resource.Get(ctx, objectName(owner), metav1.GetOptions{}); e == nil {
		t.Fatal("object remains")
	}
}

type memoryStore struct {
	mu     sync.Mutex
	values []string
}

func (s *memoryStore) apply(_ context.Context, _ string, ops []operation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.values = transform(s.values, ops)
	return nil
}

func TestCRUDReplace(t *testing.T) {
	ctx := context.Background()
	c := fake.NewSimpleDynamicClient(runtime.NewScheme())
	s := &kubeStore{resource: c.Resource(gvr).Namespace("test")}
	a, b, d := token(1), token(2), token(3)
	check := func(want ...string) {
		t.Helper()
		obj, err := s.resource.Get(ctx, objectName(owner), metav1.GetOptions{})
		var got []string
		if apierrors.IsNotFound(err) {
			err = nil
		} else if err == nil {
			got, err = readValues(obj, owner)
		}
		if err != nil || len(got) != len(want) {
			t.Fatalf("got %v err %v want %v", got, err, want)
		}
		for i := range want {
			if want[i] != got[i] {
				t.Fatalf("got %v want %v", got, want)
			}
		}
	}
	apply := func(ops ...operation) {
		t.Helper()
		if err := s.apply(ctx, owner, ops); err != nil {
			t.Fatal(err)
		}
	}
	check()
	apply(operation{true, a}, operation{true, b})
	check(a, b)
	apply(operation{false, a}, operation{true, d})
	check(b, d)
	apply(operation{false, a}, operation{true, d})
	check(b, d)
	apply(operation{false, b})
	check(d)
	apply(operation{false, d})
	check()
	apply(operation{false, d})
	check()
}

func TestWire(t *testing.T) {
	for _, network := range []string{"udp", "tcp"} {
		t.Run(network, func(t *testing.T) {
			secret := base64.StdEncoding.EncodeToString(make([]byte, 32))
			st := &memoryStore{}
			g := &gateway{zone: zone, key: key, owners: map[string]bool{owner: true}, store: st, slots: make(chan struct{}, 16)}
			ready := make(chan struct{})
			s := &dns.Server{
				Net: network, Handler: g, MsgAcceptFunc: acceptUpdate,
				TsigSecret: map[string]string{key: secret}, NotifyStartedFunc: func() { close(ready) },
			}
			var addr string
			if network == "udp" {
				p, e := net.ListenPacket("udp", "127.0.0.1:0")
				if e != nil {
					t.Fatal(e)
				}
				s.PacketConn = p
				addr = p.LocalAddr().String()
			} else {
				l, e := net.Listen("tcp", "127.0.0.1:0")
				if e != nil {
					t.Fatal(e)
				}
				s.Listener = l
				addr = l.Addr().String()
			}
			done := make(chan error, 1)
			go func() { done <- s.ActivateAndServe() }()
			select {
			case <-ready:
			case e := <-done:
				t.Fatal(e)
			case <-time.After(time.Second):
				t.Fatal("startup timeout")
			}
			defer func() {
				if err := s.Shutdown(); err != nil {
					t.Errorf("shutdown DNS server: %v", err)
				}
			}()
			exchange := func(m *dns.Msg, signed bool) *dns.Msg {
				c := &dns.Client{Net: network, Timeout: time.Second}
				if signed {
					c.TsigSecret = map[string]string{key: secret}
					m.SetTsig(key, dns.HmacSHA256, 300, time.Now().Unix())
				}
				r, _, e := c.Exchange(m, addr)
				if e != nil {
					t.Fatal(e)
				}
				return r
			}
			send := func(m *dns.Msg, signed bool) int { return exchange(m, signed).Rcode }
			a, b := token(1), token(2)
			if send(update(owner, a, true), false) != dns.RcodeNotAuth {
				t.Fatal("unsigned accepted")
			}
			bad := update(owner, a, true)
			bad.SetTsig(key, dns.HmacSHA256, 300, time.Now().Unix())
			wrong := base64.StdEncoding.EncodeToString([]byte(token(2)))
			client := dns.Client{Net: network, Timeout: time.Second, TsigSecret: map[string]string{key: wrong}}
			if r, _, err := client.Exchange(bad, addr); err != nil || r.Rcode != dns.RcodeNotAuth {
				t.Fatal("expected NOTAUTH for a bad signature", err)
			}
			if send(update(owner, a, true), true) != dns.RcodeSuccess ||
				send(update(owner, b, true), true) != dns.RcodeSuccess ||
				send(update(owner, a, false), true) != dns.RcodeSuccess {
				t.Fatal("signed lifecycle failed")
			}
			q := new(dns.Msg)
			q.SetQuestion(owner, dns.TypeTXT)
			if send(q, false) != dns.RcodeNotImplemented {
				t.Fatal("QUERY not refused")
			}
			st.mu.Lock()
			got := append([]string(nil), st.values...)
			st.mu.Unlock()
			if !reflect.DeepEqual(got, []string{b}) {
				t.Fatal("wrong values after cleanup")
			}
			replacement := update(owner, b, false)
			replacement.Insert([]dns.RR{&dns.TXT{
				Hdr: dns.RR_Header{Name: owner, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 60},
				Txt: []string{a},
			}})
			if send(replacement, true) != dns.RcodeSuccess {
				t.Fatal("replace failed")
			}
			st.mu.Lock()
			got = append([]string(nil), st.values...)
			st.mu.Unlock()
			if !reflect.DeepEqual(got, []string{a}) {
				t.Fatal("replacement not visible in store")
			}
			if send(update(owner, a, false), true) != dns.RcodeSuccess {
				t.Fatal("final delete failed")
			}

			st.mu.Lock()
			defer st.mu.Unlock()
			if len(st.values) != 0 {
				t.Fatalf("values %v", st.values)
			}
		})
	}
}

func TestParallelIndependentValues(t *testing.T) {
	st := &memoryStore{}
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := st.apply(context.Background(), owner, []operation{{true, token(byte(i))}}); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if len(st.values) != 32 {
		t.Fatal("lost parallel values")
	}
	for i := 0; i < 32; i += 2 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := st.apply(context.Background(), owner, []operation{{false, token(byte(i))}}); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if len(st.values) != 16 {
		t.Fatal("incorrect parallel cleanup")
	}
	for _, v := range st.values {
		b, e := base64.RawURLEncoding.DecodeString(v)
		if e != nil || b[0]%2 != 1 {
			t.Fatal("wrong survivor")
		}
	}
}
