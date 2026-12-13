// Package notices relays policy-write notices between a platform's nodes (spec 023, duckdb-acl spec 213's stage 3):
// a node reports the version its policy write made, and every node of the platform hears it, through any replica.
// The state is a ConfigMap per platform - the orchestrator's own sequence and the newest version - written by
// compare-and-set at most once per window by a replica, and watched by every replica, whose long polls wake when the
// sequence moves. A notice is a version only: acl reads what changed from the store's log.
package notices

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	toolscache "k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/build"
)

// Prefix of the ConfigMaps, one per platform: hugr-policy-notices-<platform>.
const Prefix = "hugr-policy-notices-"

// Label marks the ConfigMaps the replicas watch (the manager caches no ConfigMaps).
const Label = "platform.hugr.io/policy-notices"

// Window is the least time between two writes of a platform's ConfigMap by one replica.
const Window = 250 * time.Millisecond

// Notice is a platform's newest notice: the orchestrator's sequence and the version a node reported.
type Notice struct {
	Seq     int64 `json:"seq"`
	Version int64 `json:"version"`
}

// Relay is one replica's part: it writes what its nodes report and wakes its long polls on what any replica wrote.
type Relay struct {
	// Reader reads the ConfigMaps from the API server, Writer writes them
	Reader    client.Reader
	Writer    client.Writer
	Namespace string
	Log       logr.Logger
	// Window between two writes of a platform's ConfigMap (0: Window)
	Window time.Duration

	mu        sync.Mutex
	platforms map[string]*platform

	reported  atomic.Int64
	relayed   atomic.Int64
	listening atomic.Int64
}

type platform struct {
	current Notice
	known   bool
	changed chan struct{} // closed when current moves, then replaced
	pending int64         // the largest version reported to this replica, not written yet
	dirty   bool
	writing bool
}

func (r *Relay) window() time.Duration {
	if r.Window > 0 {
		return r.Window
	}
	return Window
}

// get the platform's state, under r.mu
func (r *Relay) get(name string) *platform {
	if r.platforms == nil {
		r.platforms = map[string]*platform{}
	}
	p, ok := r.platforms[name]
	if !ok {
		p = &platform{changed: make(chan struct{})}
		r.platforms[name] = p
	}
	return p
}

// Report notes a version a node of the platform wrote. It is written at once, or within the window after the last
// write; it is never waited on. Reports that meet keep the largest: a node at a smaller version still hears the
// larger one.
func (r *Relay) Report(name string, version int64) {
	r.reported.Add(1)
	r.mu.Lock()
	p := r.get(name)
	if !p.dirty || version > p.pending {
		p.pending = version
	}
	p.dirty = true
	start := !p.writing
	p.writing = true
	r.mu.Unlock()
	if start {
		go r.flush(name, p)
	}
}

// flush writes the platform's pending version, then again while reports keep coming, one write per window
func (r *Relay) flush(name string, p *platform) {
	for {
		r.mu.Lock()
		if !p.dirty {
			p.writing = false
			r.mu.Unlock()
			return
		}
		version := p.pending
		p.dirty = false
		r.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := r.write(ctx, name, version)
		cancel()
		if err != nil {
			r.Log.Info("a policy notice not written, again after the window", "platform", name, "reason", err.Error())
			r.mu.Lock()
			if !p.dirty || version > p.pending {
				p.pending = version
			}
			p.dirty = true
			r.mu.Unlock()
		}
		time.Sleep(r.window())
	}
}

// write the next notice by compare-and-set: the sequence plus one, and the larger of the version and the one stored.
// The version never goes back, so two replicas' writes that meet cannot leave a node told only the smaller one; a
// version forged larger makes the nodes read the store at every check (they poll), never miss a write.
func (r *Relay) write(ctx context.Context, name string, version int64) error {
	key := types.NamespacedName{Namespace: r.Namespace, Name: Prefix + name}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cm corev1.ConfigMap
		err := r.Reader.Get(ctx, key, &cm)
		if apierrors.IsNotFound(err) {
			cm = corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace,
				Labels: map[string]string{build.LabelManagedBy: build.ManagedBy, Label: "true"}},
				Data: map[string]string{"seq": "1", "version": strconv.FormatInt(version, 10)}}
			if err := r.Writer.Create(ctx, &cm); apierrors.IsAlreadyExists(err) {
				// another replica made it first: read it again and count on
				return apierrors.NewConflict(corev1.Resource("configmaps"), key.Name, err)
			} else if err != nil {
				return err
			}
			r.Observe(&cm)
			return nil
		}
		if err != nil {
			return err
		}
		seq, _ := strconv.ParseInt(cm.Data["seq"], 10, 64)
		if stored, err := strconv.ParseInt(cm.Data["version"], 10, 64); err == nil && stored > version {
			version = stored
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data["seq"] = strconv.FormatInt(seq+1, 10)
		cm.Data["version"] = strconv.FormatInt(version, 10)
		if err := r.Writer.Update(ctx, &cm); err != nil {
			return err
		}
		r.Observe(&cm)
		return nil
	})
}

// parse a platform's ConfigMap: its platform and its notice (false: not one of ours)
func parse(cm *corev1.ConfigMap) (string, Notice, bool) {
	name, ok := strings.CutPrefix(cm.Name, Prefix)
	if !ok || name == "" {
		return "", Notice{}, false
	}
	seq, err := strconv.ParseInt(cm.Data["seq"], 10, 64)
	if err != nil {
		return "", Notice{}, false
	}
	version, err := strconv.ParseInt(cm.Data["version"], 10, 64)
	if err != nil {
		version = -1 // "something changed"
	}
	return name, Notice{Seq: seq, Version: version}, true
}

// Observe takes a platform's ConfigMap as a replica wrote it (the watch, or this replica's own write) and wakes the
// long polls when its sequence moved, either way: a ConfigMap made again counts from 1.
func (r *Relay) Observe(cm *corev1.ConfigMap) {
	name, n, ok := parse(cm)
	if !ok {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.get(name)
	if p.known && p.current.Seq == n.Seq {
		return
	}
	p.current, p.known = n, true
	close(p.changed)
	p.changed = make(chan struct{})
}

// Forget a platform whose ConfigMap was deleted: the next poll reads the API server again.
func (r *Relay) Forget(cm *corev1.ConfigMap) {
	name, ok := strings.CutPrefix(cm.Name, Prefix)
	if !ok {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.platforms[name]; ok {
		p.known = false
	}
}

// Wait answers the platform's newest notice once its sequence differs from after, or false when ctx ends first.
// Without after (nil), the newest notice at once: {0, -1} before any, "something may have changed". Before it gives
// up it reads the ConfigMap once more from the API server: a replica whose watch fell behind still answers within a
// poll's time.
func (r *Relay) Wait(ctx context.Context, name string, after *int64) (Notice, bool) {
	r.listening.Add(1)
	defer r.listening.Add(-1)
	for {
		r.mu.Lock()
		p := r.get(name)
		known, current, changed := p.known, p.current, p.changed
		r.mu.Unlock()
		if !known {
			cm, err := r.read(ctx, name)
			_, _, ours := parse(cm)
			switch {
			case err == nil && ours:
				r.Observe(cm)
				continue
			case err == nil || apierrors.IsNotFound(err): // none yet, or one no replica wrote: count from 1
				current = Notice{Seq: 0, Version: -1}
			default:
				// the API server not read: "something may have changed" is never wrong
				r.relayed.Add(1)
				return Notice{Seq: 0, Version: -1}, true
			}
		}
		if after == nil || current.Seq != *after {
			r.relayed.Add(1)
			return current, true
		}
		select {
		case <-ctx.Done():
			last, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if cm, err := r.read(last, name); err == nil {
				if _, n, ours := parse(cm); ours && n.Seq != *after {
					r.Observe(cm)
					r.relayed.Add(1)
					return n, true
				}
			}
			return Notice{}, false
		case <-changed:
		}
	}
}

func (r *Relay) read(ctx context.Context, name string) (*corev1.ConfigMap, error) {
	var cm corev1.ConfigMap
	err := r.Reader.Get(ctx, types.NamespacedName{Namespace: r.Namespace, Name: Prefix + name}, &cm)
	return &cm, err
}

// Watch keeps the replica's notices on what any replica writes: an informer over the labelled ConfigMaps.
type Watch struct {
	Relay     *Relay
	Clientset kubernetes.Interface
}

// NeedLeaderElection: every replica answers the nodes.
func (w *Watch) NeedLeaderElection() bool { return false }

// Start watches until ctx ends.
func (w *Watch) Start(ctx context.Context) error {
	factory := informers.NewSharedInformerFactoryWithOptions(w.Clientset, 0,
		informers.WithNamespace(w.Relay.Namespace),
		informers.WithTweakListOptions(func(o *metav1.ListOptions) { o.LabelSelector = Label }))
	informer := factory.Core().V1().ConfigMaps().Informer()
	if _, err := informer.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
		AddFunc:    func(o any) { w.observe(o) },
		UpdateFunc: func(_, o any) { w.observe(o) },
		DeleteFunc: func(o any) {
			if d, ok := o.(toolscache.DeletedFinalStateUnknown); ok {
				o = d.Obj
			}
			if cm, ok := o.(*corev1.ConfigMap); ok {
				w.Relay.Forget(cm)
			}
		},
	}); err != nil {
		return err
	}
	factory.Start(ctx.Done())
	<-ctx.Done()
	factory.Shutdown()
	return nil
}

func (w *Watch) observe(o any) {
	if cm, ok := o.(*corev1.ConfigMap); ok {
		w.Relay.Observe(cm)
	}
}

// Gauges are the relay's metrics on this replica: the notices reported to it and relayed by it, and its long polls.
func (r *Relay) Gauges() []audit.Gauge {
	return []audit.Gauge{
		{Name: "hugr.policy.notices", Description: "policy-write notices, reported by nodes and relayed to them",
			Counter: true, Read: func(context.Context) []audit.Point {
				return []audit.Point{
					{Value: r.reported.Load(), Attrs: map[string]string{"direction": "reported"}},
					{Value: r.relayed.Load(), Attrs: map[string]string{"direction": "relayed"}},
				}
			}},
		{Name: "hugr.policy.listeners", Description: "the nodes' long polls open on this replica",
			Read: func(context.Context) []audit.Point {
				return []audit.Point{{Value: r.listening.Load()}}
			}},
	}
}
