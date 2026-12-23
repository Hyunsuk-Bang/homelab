package main

// Connecting to ate-api-server the way kubectl-ate does (its internal/ateclient is not importable):
// verify the server against the live servicedns ClusterTrustBundle, then send a bearer token for a
// ServiceAccount, with the audience api.<namespace>.svc. Out of the cluster the gRPC target is a
// port-forward to an ate-api-server pod; in the cluster it is the api Service.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
)

const (
	serviceDNSSigner   = "servicedns.podcert.ate.dev/identity"
	liveBundleSelector = "podcert.ate.dev/canarying=live"
	apiServerSelector  = "app=ate-api-server"
)

// apiReader is every ateapi call the dashboard makes. Holding the client as this interface,
// rather than as ateapi.ControlClient, means the dashboard cannot call a write RPC: it would not
// compile. The Substrate role granted to its identity (global viewer) enforces the same thing
// on the server.
type apiReader interface {
	ListAtespaces(ctx context.Context, in *ateapi.ListAtespacesRequest, opts ...grpc.CallOption) (*ateapi.ListAtespacesResponse, error)
	ListActors(ctx context.Context, in *ateapi.ListActorsRequest, opts ...grpc.CallOption) (*ateapi.ListActorsResponse, error)
	ListWorkers(ctx context.Context, in *ateapi.ListWorkersRequest, opts ...grpc.CallOption) (*ateapi.ListWorkersResponse, error)
	ListActorTemplates(ctx context.Context, in *ateapi.ListActorTemplatesRequest, opts ...grpc.CallOption) (*ateapi.ListActorTemplatesResponse, error)
	ListTags(ctx context.Context, in *ateapi.ListTagsRequest, opts ...grpc.CallOption) (*ateapi.ListTagsResponse, error)
}

type connOptions struct {
	namespace      string // Substrate's system namespace, ate-system
	endpoint       string // direct gRPC target; empty means port-forward
	tokenFile      string // bearer token file, reread on every call; empty means mint SA tokens
	serviceAccount string // SA to mint tokens for when tokenFile is empty
}

func dialAPI(ctx context.Context, cfg *rest.Config, cs *kubernetes.Clientset, o connOptions) (apiReader, string, error) {
	serverName := fmt.Sprintf("api.%s.svc", o.namespace)

	roots := &trustRoots{cs: cs}
	if err := roots.refresh(ctx); err != nil {
		return nil, "", err
	}
	go roots.refreshEvery(ctx, 5*time.Minute)

	var creds credentials.PerRPCCredentials
	var principal string
	if o.tokenFile != "" {
		creds = fileToken(o.tokenFile)
		principal = tokenSubject(o.tokenFile)
	} else {
		t := &saToken{cs: cs, namespace: o.namespace, name: o.serviceAccount, audience: serverName}
		creds = t
		principal = fmt.Sprintf("system:serviceaccount:%s:%s", o.namespace, o.serviceAccount)
	}

	target := o.endpoint
	if target == "" {
		addr, err := startPortForward(ctx, cfg, cs, o.namespace)
		if err != nil {
			return nil, "", err
		}
		target = addr
	}

	conn, err := grpc.NewClient(target,
		grpc.WithTransportCredentials(credentials.NewTLS(roots.tlsConfig(serverName))),
		grpc.WithPerRPCCredentials(creds),
		// api is a headless Service with one address per replica; spread calls across them.
		grpc.WithDefaultServiceConfig(`{"loadBalancingConfig":[{"round_robin":{}}]}`),
	)
	if err != nil {
		return nil, "", fmt.Errorf("dial %s: %w", target, err)
	}
	go func() { <-ctx.Done(); conn.Close() }()
	return ateapi.NewControlClient(conn), principal, nil
}

// trustRoots holds the CAs of the servicedns signer, which rotate, so they are reloaded from the
// ClusterTrustBundles instead of fixed at dial time.
type trustRoots struct {
	cs   kubernetes.Interface
	pool atomic.Pointer[x509.CertPool]
}

func (r *trustRoots) refresh(ctx context.Context) error {
	list, err := r.cs.CertificatesV1().ClusterTrustBundles().List(ctx, metav1.ListOptions{LabelSelector: liveBundleSelector})
	if err != nil {
		return fmt.Errorf("list ClusterTrustBundles: %w", err)
	}
	pool := x509.NewCertPool()
	found := false
	for _, b := range list.Items {
		if b.Spec.SignerName != serviceDNSSigner {
			continue
		}
		if !pool.AppendCertsFromPEM([]byte(b.Spec.TrustBundle)) {
			return fmt.Errorf("ClusterTrustBundle %s holds no certificates", b.Name)
		}
		found = true
	}
	if !found {
		return fmt.Errorf("no live ClusterTrustBundle for signer %s", serviceDNSSigner)
	}
	r.pool.Store(pool)
	return nil
}

func (r *trustRoots) refreshEvery(ctx context.Context, d time.Duration) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := r.refresh(ctx); err != nil {
				log.Printf("keeping the previous trust roots: %v", err)
			}
		}
	}
}

// tlsConfig verifies the server against the current pool on every handshake. Go's built-in
// verification takes RootCAs once, so it is switched off with InsecureSkipVerify and replaced by
// VerifyConnection, which does the same chain and hostname check against the pool as it stands.
// A handshake is never accepted without that check passing.
func (r *trustRoots) tlsConfig(serverName string) *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		ServerName:         serverName,
		InsecureSkipVerify: true,
		VerifyConnection: func(st tls.ConnectionState) error {
			if len(st.PeerCertificates) == 0 {
				return errors.New("ate-api-server sent no certificate")
			}
			opts := x509.VerifyOptions{
				DNSName:       serverName,
				Roots:         r.pool.Load(),
				Intermediates: x509.NewCertPool(),
				KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			}
			for _, c := range st.PeerCertificates[1:] {
				opts.Intermediates.AddCert(c)
			}
			_, err := st.PeerCertificates[0].Verify(opts)
			return err
		},
	}
}

// saToken mints tokens for a ServiceAccount through the TokenRequest API and renews each one
// well before it expires.
type saToken struct {
	cs        kubernetes.Interface
	namespace string
	name      string
	audience  string

	mu      sync.Mutex
	token   string
	expires time.Time
}

func (t *saToken) GetRequestMetadata(ctx context.Context, _ ...string) (map[string]string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if time.Until(t.expires) < 10*time.Minute {
		secs := int64(3600)
		tr, err := t.cs.CoreV1().ServiceAccounts(t.namespace).CreateToken(ctx, t.name, &authv1.TokenRequest{
			Spec: authv1.TokenRequestSpec{Audiences: []string{t.audience}, ExpirationSeconds: &secs},
		}, metav1.CreateOptions{})
		if err != nil {
			return nil, fmt.Errorf("create token for %s/%s: %w", t.namespace, t.name, err)
		}
		t.token, t.expires = tr.Status.Token, tr.Status.ExpirationTimestamp.Time
	}
	return map[string]string{"authorization": "Bearer " + t.token}, nil
}

func (t *saToken) RequireTransportSecurity() bool { return true }

// fileToken rereads its file on every call, so a projected ServiceAccount token the kubelet
// rotates is always current.
type fileToken string

func (f fileToken) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	b, err := os.ReadFile(string(f))
	if err != nil {
		return nil, err
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return nil, fmt.Errorf("token file %s is empty", string(f))
	}
	return map[string]string{"authorization": "Bearer " + tok}, nil
}

func (fileToken) RequireTransportSecurity() bool { return true }

// tokenSubject reads the sub claim of a JWT, only to show which principal the page calls as.
// Nothing here verifies the token; ate-api-server does.
func tokenSubject(path string) string {
	fallback := "token from " + path
	b, err := os.ReadFile(path)
	if err != nil {
		return fallback
	}
	parts := strings.Split(strings.TrimSpace(string(b)), ".")
	if len(parts) != 3 {
		return fallback
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return fallback
	}
	var claims struct {
		Sub string `json:"sub"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Sub == "" {
		return fallback
	}
	return claims.Sub
}

// startPortForward forwards a fixed local port to port 443 of a ready ate-api-server pod and keeps
// it up: when the pod goes away the forward ends, and the loop picks another pod on the same local
// port, so the gRPC connection only sees a reconnect.
func startPortForward(ctx context.Context, cfg *rest.Config, cs *kubernetes.Clientset, namespace string) (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()

	firstReady := make(chan struct{})
	var once sync.Once
	firstErr := make(chan error, 1)
	go func() {
		for attempt := 0; ctx.Err() == nil; attempt++ {
			err := forwardOnce(ctx, cfg, cs, namespace, port, func() { once.Do(func() { close(firstReady) }) })
			if ctx.Err() != nil {
				return
			}
			if attempt == 0 {
				select {
				case firstErr <- err:
				default:
				}
			}
			log.Printf("port-forward to ate-api-server ended (%v); reconnecting", err)
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
		}
	}()

	select {
	case <-firstReady:
		return fmt.Sprintf("127.0.0.1:%d", port), nil
	case err := <-firstErr:
		return "", fmt.Errorf("port-forward to ate-api-server: %w", err)
	case <-time.After(30 * time.Second):
		return "", errors.New("port-forward to ate-api-server: not ready after 30s")
	}
}

func forwardOnce(ctx context.Context, cfg *rest.Config, cs *kubernetes.Clientset, namespace string, port int, onReady func()) error {
	pods, err := cs.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: apiServerSelector})
	if err != nil {
		return err
	}
	pod := ""
	for _, p := range pods.Items {
		if p.DeletionTimestamp == nil && podReady(&p) {
			pod = p.Name
			break
		}
	}
	if pod == "" {
		return fmt.Errorf("no ready pod matches %s in %s", apiServerSelector, namespace)
	}

	rt, upgrader, err := spdy.RoundTripperFor(cfg)
	if err != nil {
		return err
	}
	url := cs.CoreV1().RESTClient().Post().Resource("pods").Namespace(namespace).Name(pod).SubResource("portforward").URL()
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: rt}, http.MethodPost, url)

	stop, ready := make(chan struct{}), make(chan struct{})
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			close(stop)
		case <-done:
		}
	}()
	go func() {
		select {
		case <-ready:
			log.Printf("forwarding 127.0.0.1:%d to %s/%s:443", port, namespace, pod)
			onReady()
		case <-done:
		}
	}()

	fw, err := portforward.NewOnAddresses(dialer, []string{"127.0.0.1"}, []string{fmt.Sprintf("%d:443", port)}, stop, ready, io.Discard, logWriter{})
	if err != nil {
		return err
	}
	return fw.ForwardPorts()
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

type logWriter struct{}

func (logWriter) Write(b []byte) (int, error) {
	log.Printf("port-forward: %s", strings.TrimSpace(string(b)))
	return len(b), nil
}
