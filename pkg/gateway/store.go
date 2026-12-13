package gateway

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

var gvr = schema.GroupVersionResource{Group: "externaldns.k8s.io", Version: "v1alpha1", Resource: "dnsendpoints"}

const managedLabel = "rfc2136-gateway.example.org/managed"
const maxTargets = 64

var errOwnerBusy = errors.New("TXT owner busy")

type kubeStore struct {
	resource              dynamic.ResourceInterface
	metrics               *metrics
	maxTxtRecordsPerOwner int
}

// A zero-valued store retains the full CRUD capacity. Run configures the
// deployment limit explicitly; the runtime default is one.
func (s *kubeStore) checkTargetLimit(values []string) error {
	if len(values) > maxTargets {
		return fmt.Errorf("too many targets")
	}
	if s.maxTxtRecordsPerOwner > 0 && len(values) > s.maxTxtRecordsPerOwner {
		return errOwnerBusy
	}
	return nil
}

func objectName(owner string) string {
	sum := sha256.Sum256([]byte(owner))
	return fmt.Sprintf("acme-%x", sum[:24])
}

func transform(old []string, ops []operation) []string {
	set := map[string]bool{}
	for _, v := range old {
		set[v] = true
	}
	for _, op := range ops {
		if op.add {
			set[op.value] = true
		} else {
			delete(set, op.value)
		}
	}
	out := make([]string, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func endpoint(owner string, values []string) []interface{} {
	targets := make([]interface{}, len(values))
	for i, v := range values {
		targets[i] = v
	}
	return []interface{}{
		map[string]interface{}{
			"dnsName":    strings.TrimSuffix(owner, "."),
			"recordType": "TXT", "recordTTL": int64(60), "targets": targets,
		},
	}
}

func readValues(obj *unstructured.Unstructured, owner string) ([]string, error) {
	if obj.GetLabels()[managedLabel] != "true" {
		return nil, fmt.Errorf("object not managed by gateway")
	}
	es, ok, e := unstructured.NestedSlice(obj.Object, "spec", "endpoints")
	if e != nil || !ok || len(es) != 1 {
		return nil, fmt.Errorf("unexpected endpoint structure")
	}
	ep, ok := es[0].(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("invalid endpoint")
	}
	name, _ := ep["dnsName"].(string)
	if canonical(name) != owner || ep["recordType"] != "TXT" {
		return nil, fmt.Errorf("unexpected endpoint owner or type")
	}
	vs, ok, e := unstructured.NestedStringSlice(ep, "targets")
	if e != nil || !ok {
		return nil, fmt.Errorf("invalid targets")
	}
	if len(vs) > maxTargets {
		return nil, fmt.Errorf("too many targets")
	}
	for _, v := range vs {
		if !validToken(v) {
			return nil, fmt.Errorf("invalid stored target")
		}
	}
	sort.Strings(vs)
	return vs, nil
}

func (s *kubeStore) observe(ctx context.Context, verb string, start time.Time, err error) {
	result := apiResult(err)
	if s.metrics != nil {
		s.metrics.kubeRequests.WithLabelValues(verb, result).Inc()
		s.metrics.kubeDuration.WithLabelValues(verb).Observe(time.Since(start).Seconds())
		if result == "conflict" || result == "already_exists" {
			s.metrics.conflicts.Inc()
		}
	}
	slog.Debug("kubernetes_request", "request_id", ctx.Value(requestIDKey{}),
		"verb", verb, "result", result, "duration_ms", float64(time.Since(start).Microseconds())/1000)
}

// A missing API route or proxy 404 does not confirm that cleanup succeeded.
func endpointNotFound(err error, name string) bool {
	var status apierrors.APIStatus
	if !apierrors.IsNotFound(err) || apierrors.IsUnexpectedServerError(err) || !errors.As(err, &status) {
		return false
	}
	d := status.Status().Details
	return d != nil && d.Name == name && d.Group == gvr.Group && d.Kind == gvr.Resource
}

func (s *kubeStore) apply(ctx context.Context, owner string, ops []operation) error {
	name := objectName(owner)
	// API resourceVersion protects concurrent requests across replicas; retries reread the object.
	for attempt := 0; attempt < 7; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		start := time.Now()
		obj, e := s.resource.Get(ctx, name, metav1.GetOptions{})
		s.observe(ctx, "get", start, e)
		if endpointNotFound(e, name) {
			values := transform(nil, ops)
			if len(values) == 0 {
				return nil
			}
			if err := s.checkTargetLimit(values); err != nil {
				return err
			}
			obj = &unstructured.Unstructured{Object: map[string]interface{}{
				"apiVersion": "externaldns.k8s.io/v1alpha1", "kind": "DNSEndpoint",
				"metadata": map[string]interface{}{
					"name": name, "labels": map[string]interface{}{managedLabel: "true"},
				},
				"spec": map[string]interface{}{"endpoints": endpoint(owner, values)},
			}}
			start = time.Now()
			_, e = s.resource.Create(ctx, obj, metav1.CreateOptions{})
			s.observe(ctx, "create", start, e)
			if e == nil {
				return nil
			}
			if !apierrors.IsAlreadyExists(e) && !apierrors.IsConflict(e) {
				return e
			}
		} else if e != nil {
			return e
		} else {
			old, readErr := readValues(obj, owner)
			if readErr != nil {
				return readErr
			}
			// A terminating object cannot retain even a repeated ADD.
			if obj.GetDeletionTimestamp() != nil {
				if len(transform(nil, ops)) != 0 {
					return errOwnerBusy
				}
				return nil
			}
			values := transform(old, ops)
			if err := s.checkTargetLimit(values); err != nil {
				return err
			}
			if slices.Equal(old, values) && len(values) > 0 {
				return nil
			}
			if len(values) == 0 {
				rv, uid := obj.GetResourceVersion(), obj.GetUID()
				start = time.Now()
				e = s.resource.Delete(ctx, name, metav1.DeleteOptions{
					Preconditions: &metav1.Preconditions{ResourceVersion: &rv, UID: &uid},
				})
				s.observe(ctx, "delete", start, e)
				if e == nil || endpointNotFound(e, name) {
					return nil
				}
				if !apierrors.IsConflict(e) {
					return e
				}
			} else {
				if e = unstructured.SetNestedSlice(obj.Object, endpoint(owner, values), "spec", "endpoints"); e != nil {
					return e
				}
				start = time.Now()
				_, e = s.resource.Update(ctx, obj, metav1.UpdateOptions{})
				s.observe(ctx, "update", start, e)
				if e == nil {
					return nil
				}
				if !apierrors.IsConflict(e) && !endpointNotFound(e, name) {
					return e
				}
			}
		}
		if attempt == 6 {
			break
		}
		if s.metrics != nil {
			s.metrics.retries.Inc()
		}
		slog.Warn("kubernetes_retry", "request_id", ctx.Value(requestIDKey{}), "attempt", attempt+1, "reason", apiResult(e))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 25 * time.Millisecond):
		}
	}
	return fmt.Errorf("concurrent update retry limit")
}
