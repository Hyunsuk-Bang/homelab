package edge

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

// Registry keeps one controller-runtime Cluster (a client plus an informer cache) per tenant,
// built from the kubeconfig Secret CAPI writes for it. It is a manager Runnable: tenant caches
// run under the manager's context and stop with it.
//
// This is a small version of Cluster API's ClusterCache, kept local so caas doesn't depend on
// the Cluster API module (the same reason internal/render uses unstructured objects).
type Registry struct {
	Scheme *runtime.Scheme

	mu      sync.Mutex
	base    context.Context
	tenants map[types.NamespacedName]*TenantConn
}

// TenantConn is a live connection to one tenant.
type TenantConn struct {
	Cluster cluster.Cluster
	// Watching records that the edge controller has added its watches on this cache.
	Watching bool

	config  *rest.Config
	version string // kubeconfig Secret resourceVersion this connection was built from
	cancel  context.CancelFunc
}

// Start implements manager.Runnable.
func (r *Registry) Start(ctx context.Context) error {
	r.mu.Lock()
	r.base = ctx
	r.mu.Unlock()
	<-ctx.Done()
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, t := range r.tenants {
		t.cancel()
		delete(r.tenants, key)
	}
	return nil
}

// Get returns the connection for a tenant, building (or rebuilding, when the kubeconfig Secret
// changed) it from kubeconfig. fresh is true for a new connection, whose watches still need
// adding.
func (r *Registry) Get(key types.NamespacedName, kubeconfig []byte, version string) (conn *TenantConn, fresh bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.base == nil {
		return nil, false, errors.New("edge registry not started yet")
	}
	if t, ok := r.tenants[key]; ok {
		if t.version == version {
			return t, false, nil
		}
		t.cancel() // kubeconfig rotated: rebuild
		delete(r.tenants, key)
	}

	cfg, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return nil, false, fmt.Errorf("tenant kubeconfig: %w", err)
	}
	cfg.UserAgent = "caas-edge"
	cl, err := cluster.New(cfg, func(o *cluster.Options) { o.Scheme = r.Scheme })
	if err != nil {
		return nil, false, fmt.Errorf("tenant client: %w", err)
	}
	ctx, cancel := context.WithCancel(r.base)
	go func() {
		if err := cl.Start(ctx); err != nil {
			logf.FromContext(r.base).Error(err, "tenant cache stopped", "tenant", key)
		}
	}()
	t := &TenantConn{Cluster: cl, config: cfg, version: version, cancel: cancel}
	if r.tenants == nil {
		r.tenants = map[types.NamespacedName]*TenantConn{}
	}
	r.tenants[key] = t
	return t, true, nil
}

// Stop closes a tenant's connection, if any.
func (r *Registry) Stop(key types.NamespacedName) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t, ok := r.tenants[key]; ok {
		t.cancel()
		delete(r.tenants, key)
	}
}

// Reachable asks the tenant API server for its version, with a short timeout. Cached reads
// keep answering from memory when a tenant goes away, so this is the liveness signal.
func (t *TenantConn) Reachable(ctx context.Context) error {
	cfg := rest.CopyConfig(t.config)
	cfg.Timeout = 5 * time.Second
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { _, err := dc.ServerVersion(); done <- err }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
