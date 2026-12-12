package notices

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

type counted struct {
	client.WithWatch
	writes atomic.Int64
	fail   atomic.Int64 // writes to refuse before one passes
}

func newClient(t *testing.T) *counted {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	c := &counted{}
	c.WithWatch = fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if c.fail.Add(-1) >= 0 {
				return errors.New("the API server is away")
			}
			c.writes.Add(1)
			return cl.Create(ctx, obj, opts...)
		},
		Update: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if c.fail.Add(-1) >= 0 {
				return errors.New("the API server is away")
			}
			c.writes.Add(1)
			return cl.Update(ctx, obj, opts...)
		},
	}).Build()
	return c
}

func newRelay(c client.Client) *Relay {
	return &Relay{Reader: c, Writer: c, Namespace: "hugr", Log: logr.Discard(), Window: 50 * time.Millisecond}
}

func stored(t *testing.T, c client.Client, name string) Notice {
	t.Helper()
	var cm corev1.ConfigMap
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: "hugr", Name: Prefix + name}, &cm); err != nil {
		return Notice{Seq: 0, Version: -1}
	}
	_, n, _ := parse(&cm)
	return n
}

func wait(t *testing.T, r *Relay, name string, after *int64, within time.Duration) (Notice, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	return r.Wait(ctx, name, after)
}

func seq(n int64) *int64 { return &n }

// a report is written at once, and a long poll after the previous sequence is answered with it
func TestReportWakesAPoll(t *testing.T) {
	c := newClient(t)
	r := newRelay(c)
	if n, ok := wait(t, r, "hugr", nil, time.Second); !ok || n != (Notice{Seq: 0, Version: -1}) {
		t.Fatalf("before any notice, without after: %+v %v, want {0 -1} at once", n, ok)
	}
	got := make(chan Notice, 1)
	go func() {
		n, _ := wait(t, r, "hugr", seq(0), 5*time.Second)
		got <- n
	}()
	time.Sleep(20 * time.Millisecond)
	r.Report("hugr", 41)
	select {
	case n := <-got:
		if n != (Notice{Seq: 1, Version: 41}) {
			t.Errorf("answered %+v, want {1 41}", n)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the poll was not woken")
	}
	if n, ok := wait(t, r, "hugr", nil, time.Second); !ok || n != (Notice{Seq: 1, Version: 41}) {
		t.Errorf("without after: %+v, want {1 41} at once", n)
	}
}

// a long poll at the current sequence waits, and answers nothing when its time is up
func TestPollTimesOut(t *testing.T) {
	r := newRelay(newClient(t))
	r.Report("hugr", 7)
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	if n, ok := wait(t, r, "hugr", seq(1), 150*time.Millisecond); ok {
		t.Errorf("answered %+v at the current sequence", n)
	}
	if time.Since(start) < 140*time.Millisecond {
		t.Error("the poll did not wait")
	}
	if _, ok := wait(t, r, "hugr", seq(0), time.Second); !ok {
		t.Error("a poll after an older sequence was not answered at once")
	}
}

// a burst of reports costs a write per window, and the last write carries the newest version
func TestBurstIsCoalesced(t *testing.T) {
	c := newClient(t)
	r := newRelay(c)
	for v := int64(1); v <= 200; v++ {
		r.Report("hugr", v)
	}
	time.Sleep(300 * time.Millisecond)
	if w := c.writes.Load(); w < 1 || w > 3 {
		t.Errorf("200 reports in a burst made %d writes, want 1-3", w)
	}
	if n := stored(t, c, "hugr"); n.Version != 200 {
		t.Errorf("stored %+v, want version 200", n)
	}
	if reported, relayed, _ := r.reported.Load(), r.relayed.Load(), 0; reported != 200 || relayed != 0 {
		t.Errorf("counts: reported %d relayed %d", reported, relayed)
	}
}

// a write the API server refused is written again, the newest version kept
func TestFailedWriteIsRetried(t *testing.T) {
	c := newClient(t)
	c.fail.Store(2)
	r := newRelay(c)
	r.Report("hugr", 5)
	deadline := time.Now().Add(3 * time.Second)
	for stored(t, c, "hugr").Version != 5 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := stored(t, c, "hugr"); n != (Notice{Seq: 1, Version: 5}) {
		t.Errorf("after two refused writes: %+v, want {1 5}", n)
	}
}

// a platform's notice wakes only its own platform's polls
func TestPlatformsAreApart(t *testing.T) {
	r := newRelay(newClient(t))
	got := make(chan bool, 1)
	go func() {
		_, ok := wait(t, r, "other", seq(0), 400*time.Millisecond)
		got <- ok
	}()
	time.Sleep(20 * time.Millisecond)
	r.Report("hugr", 3)
	if <-got {
		t.Error("platform other's poll was answered by platform hugr's notice")
	}
}

// two replicas over one API server: a replica's write reaches the other's polls through the watch (here, its event)
func TestReplicasWakeEachOther(t *testing.T) {
	c := newClient(t)
	a, b := newRelay(c), newRelay(c)
	got := make(chan Notice, 1)
	go func() {
		n, _ := wait(t, b, "hugr", seq(0), 3*time.Second)
		got <- n
	}()
	time.Sleep(20 * time.Millisecond)
	a.Report("hugr", 9)
	time.Sleep(100 * time.Millisecond)
	var cm corev1.ConfigMap
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: "hugr", Name: Prefix + "hugr"}, &cm); err != nil {
		t.Fatal(err)
	}
	b.Observe(&cm) // the watch's update
	if n := <-got; n != (Notice{Seq: 1, Version: 9}) {
		t.Errorf("replica b answered %+v, want {1 9}", n)
	}
	// b's own report counts on from a's sequence
	b.Report("hugr", 10)
	time.Sleep(100 * time.Millisecond)
	if n := stored(t, c, "hugr"); n != (Notice{Seq: 2, Version: 10}) {
		t.Errorf("stored %+v, want {2 10}", n)
	}
}

// a deleted ConfigMap starts again from 1, and a node that waits after a larger sequence is answered at once
func TestDeletedStateStartsAgain(t *testing.T) {
	c := newClient(t)
	r := newRelay(c)
	for v := int64(1); v <= 3; v++ {
		r.Report("hugr", v)
		time.Sleep(80 * time.Millisecond)
	}
	if n := stored(t, c, "hugr"); n.Seq != 3 {
		t.Fatalf("stored %+v, want seq 3", n)
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "hugr", Name: Prefix + "hugr"}}
	if err := c.Delete(context.Background(), cm); err != nil {
		t.Fatal(err)
	}
	r.Forget(cm)
	r.Report("hugr", 4)
	time.Sleep(100 * time.Millisecond)
	if n, ok := wait(t, r, "hugr", seq(3), time.Second); !ok || n != (Notice{Seq: 1, Version: 4}) {
		t.Errorf("after the delete, a poll after 3: %+v %v, want {1 4} at once", n, ok)
	}
}

// many polls and reports at once: no race, every poll answered
func TestConcurrentPolls(t *testing.T) {
	r := newRelay(newClient(t))
	var wg sync.WaitGroup
	var answered atomic.Int64
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, ok := wait(t, r, "hugr", seq(0), 3*time.Second); ok {
				answered.Add(1)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	for v := int64(1); v <= 20; v++ {
		go r.Report("hugr", v)
	}
	wg.Wait()
	if answered.Load() != 50 {
		t.Errorf("%d of 50 polls answered", answered.Load())
	}
	if _, _, listening := r.reported.Load(), r.relayed.Load(), r.listening.Load(); listening != 0 {
		t.Errorf("%d polls still counted open", listening)
	}
}

// reports that meet keep the largest version, on one replica and across two: a node at the smaller one still hears
// the larger (the regression: the last report's version was kept)
func TestTheLargestVersionIsKept(t *testing.T) {
	c := newClient(t)
	a, b := newRelay(c), newRelay(c)
	a.Report("hugr", 10)
	a.Report("hugr", 9) // within the window: one write
	time.Sleep(150 * time.Millisecond)
	if n := stored(t, c, "hugr"); n.Version != 10 {
		t.Errorf("one replica, 10 then 9: stored %+v, want version 10", n)
	}
	b.Report("hugr", 8) // another replica, a node that wrote earlier and reported later
	time.Sleep(150 * time.Millisecond)
	if n := stored(t, c, "hugr"); n.Version != 10 || n.Seq < 2 {
		t.Errorf("replica b reported 8 after 10: stored %+v, want version 10 at a newer seq", n)
	}
}

// a replica whose watch fell behind still answers a poll before it gives up: it reads the ConfigMap once more
func TestAPollWithoutTheWatchStillAnswers(t *testing.T) {
	c := newClient(t)
	a, b := newRelay(c), newRelay(c)
	a.Report("hugr", 3)
	time.Sleep(100 * time.Millisecond)
	if n, _ := wait(t, b, "hugr", nil, time.Second); n.Seq != 1 {
		t.Fatalf("b's first poll: %+v", n)
	}
	a.Report("hugr", 4) // b never observes it: no watch here
	time.Sleep(100 * time.Millisecond)
	n, ok := wait(t, b, "hugr", seq(1), 200*time.Millisecond)
	if !ok || n != (Notice{Seq: 2, Version: 4}) {
		t.Errorf("b's poll without the watch: %+v %v, want {2 4} when its time is up", n, ok)
	}
}
