// substrate-dashboard is a read-only web view of an Agent Substrate install: atespaces, actors and
// where they run, workers and their capacity, actor templates, WorkerPools and SandboxConfigs.
//
// Run it on a workstation with a kubeconfig for the Substrate cluster; it port-forwards to
// ate-api-server like kubectl-ate does:
//
//	go run . --kubeconfig ~/.kube/substrate
//
// In the cluster, pass --endpoint api.ate-system.svc:443 and --token-file with a projected
// ServiceAccount token (audience api.ate-system.svc) for an identity holding the global viewer role.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"flag"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

//go:embed web
var webFS embed.FS

func main() {
	var (
		listen         = flag.String("listen", "127.0.0.1:8095", "address to serve the dashboard on")
		kubeconfig     = flag.String("kubeconfig", "", "kubeconfig for the Substrate cluster (default: in-cluster config, then the usual kubeconfig rules)")
		kubeContext    = flag.String("context", "", "kubeconfig context")
		namespace      = flag.String("namespace", "ate-system", "Substrate's system namespace")
		endpoint       = flag.String("endpoint", "", "ate-api-server gRPC target, such as api.ate-system.svc:443; empty port-forwards to a pod")
		tokenFile      = flag.String("token-file", "", "bearer token file for ate-api-server, reread on every call; empty mints tokens for --service-account")
		serviceAccount = flag.String("service-account", "ate-client", "ServiceAccount in --namespace to mint ate-api-server tokens for")
		cluster        = flag.String("cluster-name", "substrate", "cluster name shown in the page")
		jaegerURL      = flag.String("jaeger-url", "https://jaeger.substrate.hbanglab.com", "Jaeger UI link; empty hides it")
		promURL        = flag.String("prometheus-url", "https://prometheus.substrate.hbanglab.com", "Prometheus UI link; empty hides it")
		podNamespaces  = flag.String("pod-namespaces", "ate-system,podcertificate-controller-system", "namespaces whose pods the page lists as the control plane")
	)
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := loadConfig(*kubeconfig, *kubeContext)
	if err != nil {
		log.Fatalf("load kubeconfig: %v", err)
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		log.Fatal(err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		log.Fatal(err)
	}

	api, principal, err := dialAPI(ctx, cfg, cs, connOptions{
		namespace:      *namespace,
		endpoint:       *endpoint,
		tokenFile:      *tokenFile,
		serviceAccount: *serviceAccount,
	})
	if err != nil {
		log.Fatalf("connect to ate-api-server: %v", err)
	}
	log.Printf("calling ate-api-server as %s", principal)

	links := map[string]string{}
	if *jaegerURL != "" {
		links["Jaeger"] = *jaegerURL
	}
	if *promURL != "" {
		links["Prometheus"] = *promURL
	}
	c := &collector{
		api: api, cs: cs, dyn: dyn,
		cluster: *cluster, principal: principal, links: links,
		podNS: strings.Split(*podNamespaces, ","),
	}

	static, _ := fs.Sub(webFS, "web")
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(static))
	mux.Handle("GET /api/state", stateHandler(c))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })

	srv := &http.Server{Addr: *listen, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	log.Printf("serving the dashboard on http://%s", *listen)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

func loadConfig(path, kubeContext string) (*rest.Config, error) {
	if path == "" && kubeContext == "" {
		if cfg, err := rest.InClusterConfig(); err == nil {
			return cfg, nil
		}
	}
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = path
	return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules,
		&clientcmd.ConfigOverrides{CurrentContext: kubeContext}).ClientConfig()
}

// stateHandler serves the snapshot, reusing one for two seconds so several open tabs polling at
// once cost one round of API calls.
func stateHandler(c *collector) http.Handler {
	var mu sync.Mutex
	var cached []byte
	var at time.Time
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if time.Since(at) > 2*time.Second {
			ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
			b, err := json.Marshal(c.collect(ctx))
			cancel()
			if err != nil {
				mu.Unlock()
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			cached, at = b, time.Now()
		}
		b := cached
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(b)
	})
}
