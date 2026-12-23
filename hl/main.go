// hl switches a terminal between the homelab's Kubernetes clusters: the kubespray management
// cluster ("mgmt") and every caas tenant.
//
// Tenants and their kubeconfigs come from the caas UI (GET /api/clusters and each cluster's
// kubeconfig download), so no management credentials are needed to reach a tenant. Kubeconfigs
// are cached under ~/.kube/hl/<namespace>/<name>.kubeconfig and refreshed on every switch; the
// cache is used when caas can't be reached. The management cluster's kubeconfig is used where it
// is (kubespray's admin.conf by default), never copied.
//
// Switching is per terminal: hl sets KUBECONFIG for one shell or one command and never edits
// ~/.kube/config. Run `hl help` for the commands.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"k8s.io/client-go/discovery"
	"k8s.io/client-go/tools/clientcmd"
)

const mgmtName = "mgmt"

const usage = `hl switches a terminal between the homelab's Kubernetes clusters.

Clusters are "mgmt" (the management cluster) and each caas tenant, by name or namespace/name.

  hl ls [--probe]            list clusters; --probe checks each API server answers
  hl use NAME                switch this shell (needs the wrapper from "hl init")
  hl off                     switch this shell back (needs the wrapper)
  hl shell NAME              open a subshell on NAME; exit to return
  hl exec NAME -- CMD...     run one command on NAME, e.g. hl exec substrate -- k9s
  hl path NAME               print NAME's kubeconfig path, e.g. kubectl --kubeconfig "$(hl path mgmt)"
  hl fetch [--all | NAME...] download tenant kubeconfigs into the cache
  hl env [-u] NAME           print the export (or unset) lines hl use evaluates
  hl init zsh|bash           print the shell wrapper; add  eval "$(hl init zsh)"  to ~/.zshrc
  hl config [set KEY VALUE]  show settings, or set caas-url / mgmt-kubeconfig

Inside a switched shell, $HL_CLUSTER names the cluster (handy in a prompt).
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		var exit exitError
		if errors.As(err, &exit) {
			os.Exit(int(exit))
		}
		fmt.Fprintln(os.Stderr, "hl:", err)
		os.Exit(1)
	}
}

// exitError carries a child process's exit status through to os.Exit.
type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

func run(args []string) error {
	if len(args) == 0 {
		fmt.Print(usage)
		return nil
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	case "init":
		return cmdInit(rest)
	case "config":
		return cmdConfig(rest)
	}

	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	h := &hl{cfg: cfg, http: &http.Client{Timeout: 10 * time.Second}}
	switch cmd {
	case "ls", "list":
		return h.cmdList(rest)
	case "use":
		return errors.New("hl use changes this shell, so it needs the wrapper: add  eval \"$(hl init zsh)\"  to ~/.zshrc (or bash), or use  hl shell NAME")
	case "off":
		return errors.New("hl off needs the wrapper too: add  eval \"$(hl init zsh)\"  to ~/.zshrc (or bash)")
	case "env":
		return h.cmdEnv(rest)
	case "shell":
		return h.cmdShell(rest)
	case "exec":
		return h.cmdExec(rest)
	case "path":
		return h.cmdPath(rest)
	case "fetch":
		return h.cmdFetch(rest)
	default:
		return fmt.Errorf("unknown command %q; run hl help", cmd)
	}
}

// Settings.

type config struct {
	CaasURL        string `json:"caasURL"`
	MgmtKubeconfig string `json:"mgmtKubeconfig"`
}

func home() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}

func configPath() string {
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "hl", "config.json")
	}
	return filepath.Join(home(), ".config", "hl", "config.json")
}

func cacheDir() string { return filepath.Join(home(), ".kube", "hl") }

func defaultConfig() config {
	return config{
		CaasURL:        "https://caas.hbanglab.com",
		MgmtKubeconfig: filepath.Join(home(), "homelab", "ansible", "kubespray", "inventory", "mgmt", "artifacts", "admin.conf"),
	}
}

// loadConfig is the defaults, then the config file, then HL_CAAS_URL and HL_MGMT_KUBECONFIG.
func loadConfig() (config, error) {
	cfg := defaultConfig()
	b, err := os.ReadFile(configPath())
	switch {
	case err == nil:
		var file config
		if err := json.Unmarshal(b, &file); err != nil {
			return cfg, fmt.Errorf("%s: %w", configPath(), err)
		}
		if file.CaasURL != "" {
			cfg.CaasURL = file.CaasURL
		}
		if file.MgmtKubeconfig != "" {
			cfg.MgmtKubeconfig = file.MgmtKubeconfig
		}
	case !errors.Is(err, os.ErrNotExist):
		return cfg, err
	}
	if v := os.Getenv("HL_CAAS_URL"); v != "" {
		cfg.CaasURL = v
	}
	if v := os.Getenv("HL_MGMT_KUBECONFIG"); v != "" {
		cfg.MgmtKubeconfig = v
	}
	cfg.CaasURL = strings.TrimRight(cfg.CaasURL, "/")
	return cfg, nil
}

func cmdConfig(args []string) error {
	if len(args) == 0 {
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		fmt.Printf("config file      %s\ncaas-url         %s\nmgmt-kubeconfig  %s\nkubeconfig cache %s\n",
			configPath(), cfg.CaasURL, cfg.MgmtKubeconfig, cacheDir())
		return nil
	}
	if len(args) != 3 || args[0] != "set" {
		return errors.New("usage: hl config set caas-url URL | hl config set mgmt-kubeconfig PATH")
	}
	var file config
	if b, err := os.ReadFile(configPath()); err == nil {
		_ = json.Unmarshal(b, &file)
	}
	switch args[1] {
	case "caas-url":
		file.CaasURL = args[2]
	case "mgmt-kubeconfig":
		p, err := filepath.Abs(args[2])
		if err != nil {
			return err
		}
		file.MgmtKubeconfig = p
	default:
		return fmt.Errorf("unknown setting %q; settings are caas-url and mgmt-kubeconfig", args[1])
	}
	b, _ := json.MarshalIndent(file, "", "  ")
	if err := writeFile(configPath(), append(b, '\n'), 0o644); err != nil {
		return err
	}
	fmt.Printf("set %s in %s\n", args[1], configPath())
	return nil
}

// Clusters.

type hl struct {
	cfg  config
	http *http.Client
}

// tenant is one entry of caas's GET /api/clusters.
type tenant struct {
	Name                 string `json:"name"`
	Namespace            string `json:"namespace"`
	Phase                string `json:"phase"`
	Ready                bool   `json:"ready"`
	Message              string `json:"message"`
	KubernetesVersion    string `json:"kubernetesVersion"`
	ControlPlaneEndpoint string `json:"controlPlaneEndpoint"`
	Workers              struct {
		Desired int32 `json:"desired"`
		Ready   int32 `json:"ready"`
	} `json:"workers"`
	Kubeconfig string `json:"kubeconfig"`
}

func (t tenant) ref() string { return t.Namespace + "/" + t.Name }

func (t tenant) cachePath() string {
	return filepath.Join(cacheDir(), t.Namespace, t.Name+".kubeconfig")
}

func (h *hl) tenants(ctx context.Context) ([]tenant, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.cfg.CaasURL+"/api/clusters", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := h.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s/api/clusters answered %s (a caas without the JSON list?)", h.cfg.CaasURL, resp.Status)
	}
	var body struct {
		Clusters []tenant `json:"clusters"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("decode %s/api/clusters: %w", h.cfg.CaasURL, err)
	}
	return body.Clusters, nil
}

// target is a cluster resolved to a kubeconfig on disk.
type target struct {
	name       string // what $HL_CLUSTER shows: mgmt, a tenant name, or namespace/name
	kubeconfig string
}

// resolve finds NAME and makes sure its kubeconfig is on disk: mgmt's as configured; a tenant's
// freshly downloaded from caas, or the cached copy when caas can't be reached.
func (h *hl) resolve(ctx context.Context, name string) (target, error) {
	if name == mgmtName {
		if _, err := os.Stat(h.cfg.MgmtKubeconfig); err != nil {
			return target{}, fmt.Errorf("management kubeconfig: %w; point hl at it with  hl config set mgmt-kubeconfig PATH", err)
		}
		return target{name: mgmtName, kubeconfig: h.cfg.MgmtKubeconfig}, nil
	}

	list, listErr := h.tenants(ctx)
	if listErr != nil {
		cached, err := findCached(name)
		if err != nil {
			return target{}, fmt.Errorf("can't reach caas (%v) and %w", listErr, err)
		}
		fmt.Fprintf(os.Stderr, "hl: can't reach caas (%v); using the cached kubeconfig %s\n", listErr, cached)
		return target{name: name, kubeconfig: cached}, nil
	}
	t, err := pick(list, name)
	if err != nil {
		return target{}, err
	}
	display := t.Name
	if strings.Contains(name, "/") {
		display = t.ref()
	}
	path, err := h.download(ctx, t)
	if err != nil {
		if _, statErr := os.Stat(t.cachePath()); statErr == nil {
			fmt.Fprintf(os.Stderr, "hl: %v; using the cached kubeconfig\n", err)
			return target{name: display, kubeconfig: t.cachePath()}, nil
		}
		return target{}, err
	}
	return target{name: display, kubeconfig: path}, nil
}

// pick matches NAME as namespace/name, or as a bare name that only one namespace holds.
func pick(list []tenant, name string) (tenant, error) {
	var matches []tenant
	for _, t := range list {
		if t.ref() == name || t.Name == name {
			matches = append(matches, t)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		names := []string{mgmtName}
		for _, t := range list {
			names = append(names, t.Name)
		}
		return tenant{}, fmt.Errorf("no cluster named %q; clusters are %s", name, strings.Join(names, ", "))
	default:
		refs := make([]string, len(matches))
		for i, t := range matches {
			refs[i] = t.ref()
		}
		return tenant{}, fmt.Errorf("%q is in more than one namespace; say which: %s", name, strings.Join(refs, ", "))
	}
}

func findCached(name string) (string, error) {
	var pattern string
	if strings.Contains(name, "/") {
		pattern = filepath.Join(cacheDir(), name+".kubeconfig")
	} else {
		pattern = filepath.Join(cacheDir(), "*", name+".kubeconfig")
	}
	found, _ := filepath.Glob(pattern)
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return "", fmt.Errorf("no cached kubeconfig for %q", name)
	default:
		return "", fmt.Errorf("%q is cached for more than one namespace; say namespace/name", name)
	}
}

// download saves a tenant's kubeconfig into the cache, checking it is a kubeconfig and not an
// error page, and writing it 0600 since it holds the tenant's admin credentials.
func (h *hl) download(ctx context.Context, t tenant) (string, error) {
	if t.Kubeconfig == "" {
		state := t.Phase
		if state == "" {
			state = "not started"
		}
		return "", fmt.Errorf("%s has no kubeconfig yet (phase: %s)", t.ref(), state)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.cfg.CaasURL+t.Kubeconfig, nil)
	if err != nil {
		return "", err
	}
	resp, err := h.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("download %s's kubeconfig: %w", t.ref(), err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s's kubeconfig: caas answered %s", t.ref(), resp.Status)
	}
	kc, err := clientcmd.Load(body)
	if err != nil || len(kc.Clusters) == 0 {
		return "", fmt.Errorf("download %s's kubeconfig: caas sent something that isn't a kubeconfig", t.ref())
	}
	if err := writeFile(t.cachePath(), body, 0o600); err != nil {
		return "", err
	}
	return t.cachePath(), nil
}

// writeFile replaces path atomically, so a reader never sees half a kubeconfig.
func writeFile(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".hl-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Commands.

func (h *hl) cmdList(args []string) error {
	fs := flag.NewFlagSet("ls", flag.ContinueOnError)
	probe := fs.Bool("probe", false, "check that each API server answers")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	type row struct {
		name, ready, version, workers, endpoint, kubeconfig string
		path                                                string // kubeconfig to probe, if any
	}
	var rows []row

	mgmt := row{name: mgmtName, ready: "-", version: "-", workers: "-", kubeconfig: h.cfg.MgmtKubeconfig}
	if server, err := serverOf(h.cfg.MgmtKubeconfig); err == nil {
		mgmt.endpoint, mgmt.path = server, h.cfg.MgmtKubeconfig
	} else {
		mgmt.endpoint, mgmt.kubeconfig = "-", "missing (hl config set mgmt-kubeconfig PATH)"
	}
	rows = append(rows, mgmt)

	list, err := h.tenants(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hl: can't list tenants from caas: %v; showing cached kubeconfigs\n", err)
		// The cache still works for use, shell and exec, so show what it holds.
		cached, _ := filepath.Glob(filepath.Join(cacheDir(), "*", "*.kubeconfig"))
		for _, p := range cached {
			r := row{name: strings.TrimSuffix(filepath.Base(p), ".kubeconfig"), ready: "unknown", version: "-", workers: "-", path: p}
			if server, err := serverOf(p); err == nil {
				r.endpoint = server
			}
			if st, err := os.Stat(p); err == nil {
				r.kubeconfig = "cached " + age(st.ModTime()) + " ago"
			}
			rows = append(rows, r)
		}
	}
	for _, t := range list {
		r := row{name: t.Name, version: t.KubernetesVersion, endpoint: t.ControlPlaneEndpoint,
			workers: fmt.Sprintf("%d/%d", t.Workers.Ready, t.Workers.Desired)}
		switch {
		case t.Ready:
			r.ready = "yes"
		case t.Phase != "":
			r.ready = "no (" + t.Phase + ")"
		default:
			r.ready = "no"
		}
		if r.endpoint == "" {
			r.endpoint = "-"
		}
		if st, err := os.Stat(t.cachePath()); err == nil {
			r.kubeconfig = "cached " + age(st.ModTime()) + " ago"
			r.path = t.cachePath()
		} else if t.Kubeconfig != "" {
			r.kubeconfig = "not fetched"
		} else {
			r.kubeconfig = "not issued yet"
		}
		rows = append(rows, r)
	}

	reach := make([]string, len(rows))
	if *probe {
		var wg sync.WaitGroup
		for i, r := range rows {
			if r.path == "" {
				reach[i] = "-"
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				reach[i] = probeAPI(r.path)
			}()
		}
		wg.Wait()
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	header := "\tNAME\tREADY\tVERSION\tWORKERS\tAPI SERVER\tKUBECONFIG"
	if *probe {
		header += "\tPROBE"
	}
	fmt.Fprintln(w, header)
	current := os.Getenv("HL_CLUSTER")
	for i, r := range rows {
		mark := " "
		if current != "" && current == r.name {
			mark = "*"
		}
		line := fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s\t%s", mark, r.name, r.ready, r.version, r.workers, r.endpoint, r.kubeconfig)
		if *probe {
			line += "\t" + reach[i]
		}
		fmt.Fprintln(w, line)
	}
	return w.Flush()
}

func serverOf(kubeconfig string) (string, error) {
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		return "", err
	}
	return strings.TrimPrefix(cfg.Host, "https://"), nil
}

// probeAPI asks the API server for its version: an answer means it is reachable and the
// kubeconfig's credentials are accepted.
func probeAPI(kubeconfig string) string {
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		return "bad kubeconfig"
	}
	cfg.Timeout = 4 * time.Second
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return "bad kubeconfig"
	}
	v, err := dc.ServerVersion()
	if err != nil {
		msg := err.Error()
		switch {
		case strings.Contains(msg, "Unauthorized"), strings.Contains(msg, "Forbidden"):
			return "rejected credentials"
		case strings.Contains(msg, "timeout"), strings.Contains(msg, "deadline"), strings.Contains(msg, "unreachable"), strings.Contains(msg, "refused"), strings.Contains(msg, "no route"):
			return "unreachable"
		default:
			return "error: " + msg
		}
	}
	return "ok " + v.GitVersion
}

func age(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

func oneName(cmd string, args []string) (string, error) {
	if len(args) != 1 || args[0] == "" {
		return "", fmt.Errorf("usage: hl %s NAME (mgmt, or a tenant from hl ls)", cmd)
	}
	return args[0], nil
}

func (h *hl) resolveArg(cmd string, args []string) (target, error) {
	name, err := oneName(cmd, args)
	if err != nil {
		return target{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return h.resolve(ctx, name)
}

func (h *hl) cmdEnv(args []string) error {
	if len(args) == 1 && args[0] == "-u" {
		fmt.Println("unset KUBECONFIG HL_CLUSTER")
		return nil
	}
	t, err := h.resolveArg("env", args)
	if err != nil {
		return err
	}
	fmt.Printf("export KUBECONFIG=%s\nexport HL_CLUSTER=%s\n", shellQuote(t.kubeconfig), shellQuote(t.name))
	return nil
}

func (h *hl) cmdPath(args []string) error {
	t, err := h.resolveArg("path", args)
	if err != nil {
		return err
	}
	fmt.Println(t.kubeconfig)
	return nil
}

func (h *hl) cmdShell(args []string) error {
	t, err := h.resolveArg("shell", args)
	if err != nil {
		return err
	}
	sh := os.Getenv("SHELL")
	if sh == "" {
		sh = "/bin/sh"
	}
	if prev := os.Getenv("HL_CLUSTER"); prev != "" {
		fmt.Fprintf(os.Stderr, "hl: this shell is already on %s; the new one nests inside it\n", prev)
	}
	fmt.Fprintf(os.Stderr, "hl: shell on %s (KUBECONFIG=%s); exit to return\n", t.name, t.kubeconfig)
	return runWith(t, sh, nil)
}

func (h *hl) cmdExec(args []string) error {
	i := indexOf(args, "--")
	if i != 1 || len(args) < 3 {
		return errors.New("usage: hl exec NAME -- COMMAND [ARGS...]")
	}
	t, err := h.resolveArg("exec", args[:1])
	if err != nil {
		return err
	}
	return runWith(t, args[2], args[3:])
}

func runWith(t target, name string, args []string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	env := make([]string, 0, len(os.Environ())+2)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "KUBECONFIG=") && !strings.HasPrefix(kv, "HL_CLUSTER=") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, "KUBECONFIG="+t.kubeconfig, "HL_CLUSTER="+t.name)
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return exitError(ee.ExitCode())
	}
	return err
}

func (h *hl) cmdFetch(args []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	list, err := h.tenants(ctx)
	if err != nil {
		return fmt.Errorf("can't list tenants from caas: %w", err)
	}
	var want []tenant
	switch {
	case len(args) == 1 && args[0] == "--all":
		want = list
	case len(args) > 0:
		for _, name := range args {
			t, err := pick(list, name)
			if err != nil {
				return err
			}
			want = append(want, t)
		}
	default:
		return errors.New("usage: hl fetch --all | hl fetch NAME...")
	}
	sort.Slice(want, func(i, j int) bool { return want[i].ref() < want[j].ref() })
	failed := 0
	for _, t := range want {
		path, err := h.download(ctx, t)
		if err != nil {
			fmt.Fprintf(os.Stderr, "hl: %v\n", err)
			failed++
			continue
		}
		fmt.Printf("%s -> %s\n", t.ref(), path)
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d kubeconfigs not fetched", failed, len(want))
	}
	return nil
}

func cmdInit(args []string) error {
	if len(args) != 1 || (args[0] != "zsh" && args[0] != "bash") {
		return errors.New("usage: hl init zsh|bash, then add  eval \"$(hl init zsh)\"  to your shell's rc file")
	}
	// The same function works in zsh and bash: only use and off change the calling shell.
	fmt.Print(`hl() {
  case "$1" in
    use)
      shift
      local __hl_env
      __hl_env="$(command hl env "$@")" || return
      eval "$__hl_env"
      ;;
    off)
      eval "$(command hl env -u)"
      ;;
    *)
      command hl "$@"
      ;;
  esac
}
`)
	return nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func indexOf(xs []string, s string) int {
	for i, x := range xs {
		if x == s {
			return i
		}
	}
	return -1
}
