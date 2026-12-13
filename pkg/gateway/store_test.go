package gateway

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic/fake"
	ktesting "k8s.io/client-go/testing"
)

func testStore() (*kubeStore, *fake.FakeDynamicClient) {
	c := fake.NewSimpleDynamicClient(runtime.NewScheme())
	return &kubeStore{resource: c.Resource(gvr).Namespace("test"), metrics: newMetrics()}, c
}

func TestStoreRetryAndNoop(t *testing.T) {
	s, c := testStore()
	ctx := context.Background()
	a, b := token(1), token(2)
	if err := s.apply(ctx, owner, []operation{{true, a}}); err != nil {
		t.Fatal(err)
	}
	c.ClearActions()
	if err := s.apply(ctx, owner, []operation{{true, a}}); err != nil {
		t.Fatal(err)
	}
	if len(c.Actions()) != 1 || c.Actions()[0].GetVerb() != "get" {
		t.Fatal("idempotent add should not write")
	}
	tries := 0
	c.PrependReactor("update", "dnsendpoints", func(ktesting.Action) (bool, runtime.Object, error) {
		tries++
		if tries == 1 {
			return true, nil, apierrors.NewConflict(gvr.GroupResource(), objectName(owner), errors.New("test conflict"))
		}
		return false, nil, nil
	})
	if err := s.apply(ctx, owner, []operation{{true, b}}); err != nil {
		t.Fatal(err)
	}
	if tries != 2 || testutil.ToFloat64(s.metrics.conflicts) != 1 || testutil.ToFloat64(s.metrics.retries) != 1 {
		t.Fatal("retry metrics or calls incorrect")
	}
	obj, err := s.resource.Get(ctx, objectName(owner), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := readValues(obj, owner)
	if err != nil || !reflect.DeepEqual(got, []string{a, b}) {
		t.Fatal("unexpected set")
	}
}

func TestCreateRace(t *testing.T) {
	s, c := testStore()
	calls := 0
	c.PrependReactor("create", "dnsendpoints", func(ktesting.Action) (bool, runtime.Object, error) {
		calls++
		if calls == 1 {
			return true, nil, apierrors.NewAlreadyExists(gvr.GroupResource(), objectName(owner))
		}
		return false, nil, nil
	})
	if err := s.apply(context.Background(), owner, []operation{{true, token(1)}}); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatal("create not retried")
	}
}

func TestStoreFailureAndCancel(t *testing.T) {
	s, c := testStore()
	c.PrependReactor("get", "dnsendpoints", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(gvr.GroupResource(), objectName(owner), errors.New("test"))
	})
	if err := s.apply(context.Background(), owner, []operation{{true, token(1)}}); !apierrors.IsForbidden(err) {
		t.Fatal("expected forbidden")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.ClearActions()
	if err := s.apply(ctx, owner, []operation{{true, token(1)}}); !errors.Is(err, context.Canceled) ||
		len(c.Actions()) != 0 {
		t.Fatal("cancellation not honored")
	}
}

func TestCleanupAfterAPIOutage(t *testing.T) {
	for _, verb := range []string{"get", "delete"} {
		t.Run(verb, func(t *testing.T) {
			s, c := testStore()
			ctx := context.Background()
			a := token(1)
			if err := s.apply(ctx, owner, []operation{{true, a}}); err != nil {
				t.Fatal(err)
			}
			offline := true
			c.PrependReactor(verb, "dnsendpoints", func(ktesting.Action) (bool, runtime.Object, error) {
				if offline {
					return true, nil, apierrors.NewNotFound(gvr.GroupResource(), "")
				}
				return false, nil, nil
			})
			remove := []operation{{false, a}}
			if err := s.apply(ctx, owner, remove); err == nil {
				t.Fatal("acknowledged cleanup while the resource API was missing")
			}
			offline = false
			for range 2 {
				if err := s.apply(ctx, owner, remove); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.resource.Get(ctx, objectName(owner), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				t.Fatal("cleanup did not converge", err)
			}
		})
	}
}

func TestTerminatingEndpoint(t *testing.T) {
	s, c := testStore()
	s.maxTxtRecordsPerOwner = 1
	ctx := context.Background()
	a, b := token(1), token(2)
	if err := s.apply(ctx, owner, []operation{{true, a}}); err != nil {
		t.Fatal(err)
	}
	obj, err := s.resource.Get(ctx, objectName(owner), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	now := metav1.Now()
	obj.SetDeletionTimestamp(&now)
	if _, err = s.resource.Update(ctx, obj, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.ClearActions()
	for _, ops := range [][]operation{{{true, a}}, {{false, a}, {true, b}}} {
		if err = s.apply(ctx, owner, ops); !errors.Is(err, errOwnerBusy) {
			t.Fatal("accepted ADD on a terminating endpoint", err)
		}
	}
	if err = s.apply(ctx, owner, []operation{{false, a}}); err != nil {
		t.Fatal(err)
	}
	for _, action := range c.Actions() {
		if action.GetVerb() != "get" {
			t.Fatal("wrote to a terminating endpoint")
		}
	}
}

func TestDeletePreconditions(t *testing.T) {
	s, c := testStore()
	ctx := context.Background()
	a := token(1)
	if err := s.apply(ctx, owner, []operation{{true, a}}); err != nil {
		t.Fatal(err)
	}
	obj, err := s.resource.Get(ctx, objectName(owner), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	obj.SetUID(types.UID("test-uid"))
	obj.SetResourceVersion("42")
	if _, err = s.resource.Update(ctx, obj, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	checked := false
	c.PrependReactor("delete", "dnsendpoints", func(action ktesting.Action) (bool, runtime.Object, error) {
		p := action.(ktesting.DeleteAction).GetDeleteOptions().Preconditions
		checked = p != nil && p.UID != nil && string(*p.UID) == "test-uid" &&
			p.ResourceVersion != nil && *p.ResourceVersion == "42"
		return false, nil, nil
	})
	if err = s.apply(ctx, owner, []operation{{false, a}}); err != nil || !checked {
		t.Fatal("missing delete preconditions", err)
	}
}

func TestRejectUnmanagedAndInvalidObjects(t *testing.T) {
	for _, kind := range []string{"unmanaged", "wrong_owner", "wrong_type", "bad_targets", "too_many"} {
		t.Run(kind, func(t *testing.T) {
			s, _ := testStore()
			ctx := context.Background()
			a := token(1)
			if err := s.apply(ctx, owner, []operation{{true, a}}); err != nil {
				t.Fatal(err)
			}
			obj, err := s.resource.Get(ctx, objectName(owner), metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "unmanaged":
				obj.SetLabels(nil)
			case "wrong_owner":
				_ = unstructured.SetNestedSlice(obj.Object, endpoint("other.example.", []string{a}), "spec", "endpoints")
			case "wrong_type":
				_ = unstructured.SetNestedSlice(obj.Object, []interface{}{
					map[string]interface{}{"dnsName": owner, "recordType": "A", "targets": []interface{}{"127.0.0.1"}},
				}, "spec", "endpoints")
			case "bad_targets":
				bad := a[:42] + "B" // Non-zero base64 padding bits.
				_ = unstructured.SetNestedSlice(obj.Object, endpoint(owner, []string{bad}), "spec", "endpoints")
			case "too_many":
				vs := make([]string, 65)
				for i := range vs {
					vs[i] = token(byte(i))
				}
				_ = unstructured.SetNestedSlice(obj.Object, endpoint(owner, vs), "spec", "endpoints")
			}
			if _, err = s.resource.Update(ctx, obj, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			if err = s.apply(ctx, owner, []operation{{false, a}}); err == nil {
				t.Fatal("invalid object mutated")
			}
		})
	}
}

func TestTargetLimit(t *testing.T) {
	s, _ := testStore()
	ops := make([]operation, 65)
	for i := range ops {
		ops[i] = operation{true, token(byte(i))}
	}
	if err := s.apply(context.Background(), owner, ops); err == nil {
		t.Fatal("limit ignored")
	}
}

func TestRetryExhaustion(t *testing.T) {
	s, c := testStore()
	ctx := context.Background()
	if err := s.apply(ctx, owner, []operation{{true, token(1)}}); err != nil {
		t.Fatal(err)
	}
	c.PrependReactor("update", "dnsendpoints", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewConflict(gvr.GroupResource(), objectName(owner), fmt.Errorf("conflict"))
	})
	if err := s.apply(ctx, owner, []operation{{true, token(2)}}); err == nil {
		t.Fatal("expected exhaustion")
	}
	if testutil.ToFloat64(s.metrics.retries) != 6 {
		t.Fatal("incorrect retry count")
	}
}
