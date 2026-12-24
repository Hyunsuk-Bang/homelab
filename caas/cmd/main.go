/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"crypto/tls"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"

	_ "k8s.io/client-go/plugin/pkg/client/auth"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
	"github.com/hbang/caas/internal/allocator"
	"github.com/hbang/caas/internal/controller"
	"github.com/hbang/caas/internal/edge"
	"github.com/hbang/caas/internal/network"
	"github.com/hbang/caas/internal/proxmox"
	"github.com/hbang/caas/internal/render"
	"github.com/hbang/caas/internal/web"
	// +kubebuilder:scaffold:imports
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))

	utilruntime.Must(caasv1alpha1.AddToScheme(scheme))
	// +kubebuilder:scaffold:scheme
}

// nolint:gocyclo
func main() {
	var metricsAddr string
	var metricsCertPath, metricsCertName, metricsCertKey string
	var webhookCertPath, webhookCertName, webhookCertKey string
	var enableLeaderElection bool
	var probeAddr string
	var secureMetrics bool
	var enableHTTP2 bool
	var tlsOpts []func(*tls.Config)
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "The address the metrics endpoint binds to. "+
		"Use :8443 for HTTPS or :8080 for HTTP, or leave as 0 to disable the metrics service.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
		"If set, the metrics endpoint is served securely via HTTPS. Use --metrics-secure=false to use HTTP instead.")
	flag.StringVar(&webhookCertPath, "webhook-cert-path", "", "The directory that contains the webhook certificate.")
	flag.StringVar(&webhookCertName, "webhook-cert-name", "tls.crt", "The name of the webhook certificate file.")
	flag.StringVar(&webhookCertKey, "webhook-cert-key", "tls.key", "The name of the webhook key file.")
	flag.StringVar(&metricsCertPath, "metrics-cert-path", "",
		"The directory that contains the metrics server certificate.")
	flag.StringVar(&metricsCertName, "metrics-cert-name", "tls.crt", "The name of the metrics server certificate file.")
	flag.StringVar(&metricsCertKey, "metrics-cert-key", "tls.key", "The name of the metrics server key file.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"If set, HTTP/2 will be enabled for the metrics and webhook servers")
	var proxmoxURL, proxmoxTokenID, proxmoxSecret string
	flag.StringVar(&proxmoxURL, "proxmox-url", os.Getenv("PROXMOX_URL"),
		"Proxmox API URL, e.g. https://192.168.10.10:8006")
	flag.StringVar(&proxmoxTokenID, "proxmox-token-id", os.Getenv("PROXMOX_TOKEN_ID"),
		"Proxmox API token id, e.g. root@pam!CAPI")
	flag.StringVar(&proxmoxSecret, "proxmox-token-secret", os.Getenv("PROXMOX_TOKEN_SECRET"),
		"Proxmox API token secret value")
	var webAddr, webNamespace, webNodeTemplates, webK8sVersions string
	flag.StringVar(&webAddr, "web-bind-address", valueOrEnv("WEB_BIND_ADDRESS", ":8080"),
		"Address the web UI binds to (empty to disable)")
	flag.StringVar(&webNamespace, "web-namespace", valueOrEnv("WEB_NAMESPACE", "default"),
		"Namespace the web UI creates TenantClusters in")
	flag.StringVar(&webNodeTemplates, "web-node-templates", valueOrEnv("WEB_NODE_TEMPLATES", ""),
		"Static node=templateID pairs; when empty, templates tagged "+proxmox.TagPrefix+"<version> are discovered on Proxmox")
	flag.StringVar(&webK8sVersions, "web-kubernetes-versions", valueOrEnv("WEB_KUBERNETES_VERSIONS", "v1.34.3"),
		"Kubernetes versions offered with --web-node-templates (ignored with discovery)")
	var netVLANRange, netSupernet, netHostRange, netLBRange, netPods, netServices, netDNS, netCPPool string
	var netSubnetPrefix, netGatewayOffset int
	flag.StringVar(&netVLANRange, "network-vlan-range", valueOrEnv("NETWORK_VLAN_RANGE", "30-33"),
		"Inclusive VLAN range auto-allocated to tenant networks, e.g. 30-99 (UniFi allows 2-4009)")
	flag.StringVar(&netSupernet, "network-node-supernet", valueOrEnv("NETWORK_NODE_SUPERNET", "10.100.0.0/16"),
		"IPv4 block carved into per-tenant node subnets")
	flag.IntVar(&netSubnetPrefix, "network-subnet-prefix", intOrEnv("NETWORK_SUBNET_PREFIX", 24),
		"Prefix length of each tenant node subnet")
	flag.IntVar(&netGatewayOffset, "network-gateway-offset", intOrEnv("NETWORK_GATEWAY_OFFSET", 1),
		"Gateway address offset within each node subnet (1 => x.x.x.1)")
	flag.StringVar(&netHostRange, "network-host-range", valueOrEnv("NETWORK_HOST_RANGE", "10-199"),
		"Offsets within each node subnet bounding worker VM IPs, e.g. 10-199")
	flag.StringVar(&netLBRange, "network-lb-range", valueOrEnv("NETWORK_LB_RANGE", "200-250"),
		"Offsets within each node subnet handed to Cilium for LoadBalancer Services (announced via ARP); "+
			"must not overlap --network-host-range; \"none\" disables")
	flag.StringVar(&netPods, "network-pods", valueOrEnv("NETWORK_PODS", "10.244.0.0/16"),
		"Pod CIDR for new tenant clusters (shared by all tenants)")
	flag.StringVar(&netServices, "network-services", valueOrEnv("NETWORK_SERVICES", "10.96.0.0/16"),
		"Service CIDR for new tenant clusters (shared by all tenants)")
	flag.StringVar(&netDNS, "network-dns", valueOrEnv("NETWORK_DNS", "8.8.8.8,1.1.1.1"),
		"Comma-separated DNS servers for tenant nodes")
	flag.StringVar(&netCPPool, "network-cp-vip-pool", valueOrEnv("NETWORK_CP_VIP_POOL", "172.17.0.0/16"),
		"Management-side pool Kamaji control-plane VIPs come from (tenants may reach it on tcp/6443)")
	// From the environment only (no flag), so a chart that sets it can't crash an older image.
	dnsDomain := os.Getenv("DNS_DOMAIN")
	// Also environment only: the storage VLAN and the GlobalInClusterIPPool its addresses come
	// from, offered to tenants with spec.storageNetwork. Unset: no storage network.
	storageNet := render.StorageNetwork{IPPool: os.Getenv("STORAGE_NETWORK_IP_POOL")}
	storageVLAN := os.Getenv("STORAGE_NETWORK_VLAN")
	var edgeGateway string
	flag.StringVar(&edgeGateway, "edge-gateway", valueOrEnv("EDGE_GATEWAY", ""),
		"namespace/name of the management cluster's internet-facing Gateway; tenants with spec.ingress "+
			"publish HTTPRoutes on it. Empty disables the edge controller")
	opts := zap.Options{
		Development: true,
	}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	disableHTTP2 := func(c *tls.Config) {
		setupLog.Info("disabling http/2")
		c.NextProtos = []string{"http/1.1"}
	}

	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, disableHTTP2)
	}

	webhookTLSOpts := tlsOpts
	webhookServerOptions := webhook.Options{
		TLSOpts: webhookTLSOpts,
	}

	if len(webhookCertPath) > 0 {
		setupLog.Info("Initializing webhook certificate watcher using provided certificates",
			"webhook-cert-path", webhookCertPath, "webhook-cert-name", webhookCertName, "webhook-cert-key", webhookCertKey)

		webhookServerOptions.CertDir = webhookCertPath
		webhookServerOptions.CertName = webhookCertName
		webhookServerOptions.KeyName = webhookCertKey
	}

	webhookServer := webhook.NewServer(webhookServerOptions)

	metricsServerOptions := metricsserver.Options{
		BindAddress:   metricsAddr,
		SecureServing: secureMetrics,
		TLSOpts:       tlsOpts,
	}

	if secureMetrics {
		metricsServerOptions.FilterProvider = filters.WithAuthenticationAndAuthorization
	}

	if len(metricsCertPath) > 0 {
		setupLog.Info("Initializing metrics certificate watcher using provided certificates",
			"metrics-cert-path", metricsCertPath, "metrics-cert-name", metricsCertName, "metrics-cert-key", metricsCertKey)

		metricsServerOptions.CertDir = metricsCertPath
		metricsServerOptions.CertName = metricsCertName
		metricsServerOptions.KeyName = metricsCertKey
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsServerOptions,
		WebhookServer:          webhookServer,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "9688a115.hbang.io",
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	netCfg := allocator.Config{
		SubnetPrefix: netSubnetPrefix, GatewayOffset: netGatewayOffset,
		Pods: netPods, Services: netServices, DNS: splitCSV(netDNS), ControlPlaneVIPPool: netCPPool,
	}
	if netCfg.VLANStart, netCfg.VLANEnd, err = allocator.ParseRange(netVLANRange); err == nil {
		netCfg.HostStart, netCfg.HostEnd, err = allocator.ParseRange(netHostRange)
	}
	if lb := strings.TrimSpace(netLBRange); err == nil && lb != "" && lb != "none" {
		if netCfg.LBStart, netCfg.LBEnd, err = allocator.ParseRange(lb); err != nil {
			err = fmt.Errorf("load balancer range: %w", err)
		}
	}
	if err == nil {
		if netCfg.NodeSupernet, err = netip.ParsePrefix(netSupernet); err != nil {
			err = fmt.Errorf("node supernet: %w", err)
		} else {
			err = netCfg.Validate()
		}
	}
	if err != nil {
		setupLog.Error(err, "invalid --network-* configuration")
		os.Exit(1)
	}
	if storageVLAN != "" {
		if storageNet.VLAN, err = strconv.Atoi(storageVLAN); err != nil || storageNet.VLAN < 2 || storageNet.VLAN > 4094 {
			err = fmt.Errorf("STORAGE_NETWORK_VLAN %q: want a VLAN ID from 2 to 4094", storageVLAN)
		}
	}
	if err == nil && (storageVLAN == "") != (storageNet.IPPool == "") {
		err = fmt.Errorf("set both STORAGE_NETWORK_VLAN and STORAGE_NETWORK_IP_POOL, or neither")
	}
	if err != nil {
		setupLog.Error(err, "invalid storage network configuration")
		os.Exit(1)
	}
	if storageNet.Enabled() {
		setupLog.Info("storage network", "vlan", storageNet.VLAN, "ipPool", storageNet.IPPool)
	}
	setupLog.Info("network allocation", "vlans", netVLANRange, "supernet", netSupernet,
		"subnetPrefix", netSubnetPrefix, "hosts", netHostRange, "loadBalancer", netLBRange, "pods", netPods, "services", netServices)

	var netProvider network.Provider = network.Noop{}
	if u := os.Getenv("UNIFI_URL"); u != "" && os.Getenv("UNIFI_API_KEY") != "" {
		site := os.Getenv("UNIFI_SITE")
		if site == "" {
			site = "default"
		}
		firewall := os.Getenv("UNIFI_FIREWALL") != "false"
		netProvider = network.NewUnifi(network.UnifiConfig{
			URL: u, APIKey: os.Getenv("UNIFI_API_KEY"), Site: site, InsecureSkipVerify: true, Firewall: firewall,
		})
		setupLog.Info("network provider: unifi", "url", u, "site", site, "firewall", firewall)
	} else {
		setupLog.Info("network provider: noop (provision networks out-of-band)")
	}

	if err := (&controller.TenantClusterReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
		Proxmox: render.ProxmoxConfig{
			URL:     proxmoxURL,
			TokenID: proxmoxTokenID,
			Secret:  proxmoxSecret,
		},
		Network:        netCfg,
		DNSDomain:      dnsDomain,
		StorageNetwork: storageNet,
		APIReader:      mgr.GetAPIReader(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "TenantCluster")
		os.Exit(1)
	}
	if err := (&controller.TenantClusterNetworkReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Provider: netProvider,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "TenantClusterNetwork")
		os.Exit(1)
	}
	edgeCfg, edgeOn, err := edge.ParseGatewayRef(edgeGateway)
	if err != nil {
		setupLog.Error(err, "invalid --edge-gateway")
		os.Exit(1)
	}
	if edgeOn {
		if err := (&controller.EdgeReconciler{
			Client:   mgr.GetClient(),
			Scheme:   mgr.GetScheme(),
			Config:   edgeCfg,
			Registry: &edge.Registry{Scheme: mgr.GetScheme()},
		}).SetupWithManager(mgr); err != nil {
			setupLog.Error(err, "unable to create controller", "controller", "Edge")
			os.Exit(1)
		}
		setupLog.Info("edge: publishing tenant HTTPRoutes", "gateway", edgeGateway)
	} else {
		setupLog.Info("edge: disabled (no --edge-gateway)")
	}
	// +kubebuilder:scaffold:builder

	if webAddr != "" {
		var templates web.TemplateSource
		switch {
		case webNodeTemplates != "":
			nodes, err := web.ParseNodeTemplates(webNodeTemplates)
			if err != nil {
				setupLog.Error(err, "invalid --web-node-templates")
				os.Exit(1)
			}
			templates = web.StaticTemplates{Nodes: nodes, Versions: splitCSV(webK8sVersions)}
			setupLog.Info("worker templates: static", "nodes", webNodeTemplates, "versions", webK8sVersions)
		case proxmoxURL != "" && proxmoxTokenID != "":
			templates = proxmox.New(proxmox.Config{
				URL: proxmoxURL, TokenID: proxmoxTokenID, Secret: proxmoxSecret, InsecureSkipVerify: true,
			})
			setupLog.Info("worker templates: discovered on Proxmox", "tag", proxmox.TagPrefix+"<version>")
		default:
			setupLog.Error(nil, "web UI needs Proxmox credentials or --web-node-templates")
			os.Exit(1)
		}
		webClient, err := client.New(mgr.GetConfig(), client.Options{Scheme: scheme})
		if err != nil {
			setupLog.Error(err, "unable to build web client")
			os.Exit(1)
		}
		srv, err := web.NewServer(webClient, webAddr, webNamespace, templates)
		if err != nil {
			setupLog.Error(err, "unable to create web server")
			os.Exit(1)
		}
		if err := mgr.Add(srv); err != nil {
			setupLog.Error(err, "unable to add web server")
			os.Exit(1)
		}
		setupLog.Info("web UI enabled", "addr", webAddr, "namespace", webNamespace)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}

func intOrEnv(env string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(env)); err == nil {
		return v
	}
	return def
}

func valueOrEnv(env, def string) string {
	if v := os.Getenv(env); v != "" {
		return v
	}
	return def
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
