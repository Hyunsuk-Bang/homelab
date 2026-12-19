"""Generates homelab-dashboard.json, the Homelab overview dashboard: python3 homelab-dashboard.py homelab-dashboard.json"""
import json
import sys

DS = {"type": "prometheus", "uid": "prometheus"}
panels = []
_id = 0
y = 0


def nid():
    global _id
    _id += 1
    return _id


def target(expr, ref="A", legend=None, instant=False, fmt=None):
    t = {"datasource": DS, "expr": expr, "refId": ref}
    if legend is not None:
        t["legendFormat"] = legend
    if instant:
        t["instant"] = True
        t["range"] = False
    if fmt:
        t["format"] = fmt
    return t


def row(title):
    global y
    panels.append({"type": "row", "title": title, "id": nid(), "collapsed": False,
                   "gridPos": {"h": 1, "w": 24, "x": 0, "y": y}, "panels": []})
    y += 1


def thresholds(*steps):
    """steps: (color, value) with the first value None."""
    return {"mode": "absolute", "steps": [{"color": c, "value": v} for c, v in steps]}


def stat(title, targets, x, w, h=4, unit=None, decimals=None, th=None, mappings=None,
         desc=None, color_mode="value", text_mode="auto", graph=False, minv=None, maxv=None):
    defaults = {"color": {"mode": "thresholds"},
                "thresholds": th or thresholds(("green", None))}
    if unit:
        defaults["unit"] = unit
    if decimals is not None:
        defaults["decimals"] = decimals
    if mappings:
        defaults["mappings"] = mappings
    if minv is not None:
        defaults["min"] = minv
    if maxv is not None:
        defaults["max"] = maxv
    p = {"type": "stat", "title": title, "id": nid(), "datasource": DS,
         "gridPos": {"h": h, "w": w, "x": x, "y": y},
         "targets": targets,
         "fieldConfig": {"defaults": defaults, "overrides": []},
         "options": {"reduceOptions": {"calcs": ["lastNotNull"], "fields": "", "values": False},
                     "colorMode": color_mode, "graphMode": "area" if graph else "none",
                     "textMode": text_mode, "justifyMode": "auto", "orientation": "auto",
                     "wideLayout": True, "showPercentChange": False}}
    if desc:
        p["description"] = desc
    panels.append(p)


def gauge(title, targets, x, w, h=4, unit="percent", th=None, minv=0, maxv=100, desc=None):
    p = {"type": "gauge", "title": title, "id": nid(), "datasource": DS,
         "gridPos": {"h": h, "w": w, "x": x, "y": y}, "targets": targets,
         "fieldConfig": {"defaults": {"unit": unit, "min": minv, "max": maxv,
                                      "color": {"mode": "thresholds"},
                                      "thresholds": th or thresholds(("green", None))},
                         "overrides": []},
         "options": {"reduceOptions": {"calcs": ["lastNotNull"], "fields": "", "values": False},
                     "showThresholdLabels": False, "showThresholdMarkers": True}}
    if desc:
        p["description"] = desc
    panels.append(p)


def timeseries(title, targets, x, w, h=8, unit=None, desc=None, overrides=None, minv=None,
               maxv=None, stack=False):
    defaults = {"custom": {"drawStyle": "line", "lineWidth": 2, "fillOpacity": 15,
                           "gradientMode": "opacity", "showPoints": "never",
                           "spanNulls": True,
                           "stacking": {"mode": "normal" if stack else "none", "group": "A"}},
                "color": {"mode": "palette-classic"}}
    if unit:
        defaults["unit"] = unit
    if minv is not None:
        defaults["min"] = minv
    if maxv is not None:
        defaults["max"] = maxv
    p = {"type": "timeseries", "title": title, "id": nid(), "datasource": DS,
         "gridPos": {"h": h, "w": w, "x": x, "y": y}, "targets": targets,
         "fieldConfig": {"defaults": defaults, "overrides": overrides or []},
         "options": {"legend": {"displayMode": "list", "placement": "bottom", "showLegend": True},
                     "tooltip": {"mode": "multi", "sort": "desc"}}}
    if desc:
        p["description"] = desc
    panels.append(p)


def table(title, targets, x, w, h, columns, desc=None, overrides=None, sort=None,
          join_field=None, exclude=()):
    """columns: ordered list of (field name in the merged frame, display name)."""
    order = {}
    rename = {}
    keep = set()
    for i, (field, display) in enumerate(columns):
        order[field] = i
        rename[field] = display
        keep.add(field)
    trans = []
    if len(targets) > 1:
        if join_field:
            trans.append({"id": "joinByField", "options": {"byField": join_field, "mode": "outer"}})
        else:
            trans.append({"id": "merge", "options": {}})
    trans.append({"id": "filterFieldsByName",
                  "options": {"include": {"names": [c[0] for c in columns]}}})
    trans.append({"id": "organize", "options": {"excludeByName": {e: True for e in exclude},
                                                "indexByName": order, "renameByName": rename}})
    if sort:
        trans.append({"id": "sortBy", "options": {"sort": [{"field": sort[0], "desc": sort[1]}]}})
    p = {"type": "table", "title": title, "id": nid(), "datasource": DS,
         "gridPos": {"h": h, "w": w, "x": x, "y": y}, "targets": targets,
         "transformations": trans,
         "fieldConfig": {"defaults": {"custom": {"align": "auto", "cellOptions": {"type": "auto"},
                                                 "inspect": False},
                                      "color": {"mode": "thresholds"},
                                      "thresholds": thresholds(("green", None))},
                         "overrides": overrides or []},
         "options": {"showHeader": True, "cellHeight": "sm",
                     "footer": {"show": False, "reducer": ["sum"], "fields": ""}}}
    if desc:
        p["description"] = desc
    panels.append(p)


def text(title, content, x, w, h):
    panels.append({"type": "text", "title": title, "id": nid(),
                   "gridPos": {"h": h, "w": w, "x": x, "y": y},
                   "options": {"mode": "markdown", "content": content}})


def colored_values(field, mapping):
    """Override that colours a table column's cell background by its text value."""
    return {"matcher": {"id": "byName", "options": field},
            "properties": [
                {"id": "custom.cellOptions", "value": {"type": "color-background", "mode": "basic"}},
                {"id": "mappings", "value": [{"type": "value", "options": {
                    k: {"color": c, "index": i} for i, (k, c) in enumerate(mapping.items())}}]}]}


def unit_override(field, unit, extra=None):
    props = [{"id": "unit", "value": unit}]
    if extra:
        props += extra
    return {"matcher": {"id": "byName", "options": field}, "properties": props}


UPS = 'ups="gx1500"'
PHASE_COLORS = {"Ready": "green", "Running": "green", "Provisioning": "blue", "Provisioned": "blue",
                "Allocating": "blue", "Pending": "yellow", "Deleting": "orange", "Failed": "red",
                "Unknown": "red"}

# --- Power -----------------------------------------------------------------------------
row("Power (CyberPower GX1500U)")
stat("Power draw", [target(f'max(network_ups_tools_ups_realpower{{{UPS}}})', instant=True)], 0, 4,
     unit="watt", th=thresholds(("green", None), ("orange", 500), ("red", 750)), graph=False,
     desc="Real power the UPS supplies to everything plugged into it (900 W rated).")
gauge("UPS load", [target(f'max(network_ups_tools_ups_load{{{UPS}}})', instant=True)], 4, 4,
      th=thresholds(("green", None), ("orange", 60), ("red", 80)))
stat("Battery", [target(f'max(network_ups_tools_battery_charge{{{UPS}}})', instant=True)], 8, 3,
     unit="percent", th=thresholds(("red", None), ("orange", 30), ("green", 60)))
stat("Runtime on battery", [target(f'max(network_ups_tools_battery_runtime{{{UPS}}})', instant=True)],
     11, 3, unit="dtdurations", th=thresholds(("red", None), ("orange", 600), ("green", 1800)),
     desc="How long the battery would last at the current load.")
stat("Power source", [target(f'max(network_ups_tools_ups_status{{{UPS},flag="OB"}})', instant=True)],
     14, 3, color_mode="background",
     mappings=[{"type": "value", "options": {
         "0": {"text": "Mains", "color": "green", "index": 0},
         "1": {"text": "Battery", "color": "red", "index": 1}}}])
stat("Input voltage", [target(f'max(network_ups_tools_input_voltage{{{UPS}}})', instant=True)], 17, 3,
     unit="volt", decimals=0,
     th=thresholds(("red", None), ("green", 108), ("red", 132)))
stat("Energy, last 24 h", [target(f'max(avg_over_time(network_ups_tools_ups_realpower{{{UPS}}}[24h])) * 24 / 1000',
                                  instant=True)], 20, 4, unit="kwatth", decimals=2,
     desc="Average power over the last 24 hours, times 24 h (less while there's under a day of data).")
y += 4
timeseries("Power draw", [
    target(f'max(network_ups_tools_ups_realpower{{{UPS}}})', legend="Real power (W)"),
], 0, 16, h=7, unit="watt", minv=0)
timeseries("Battery & load", [
    target(f'max(network_ups_tools_battery_charge{{{UPS}}})', legend="Battery charge"),
    target(f'max(network_ups_tools_ups_load{{{UPS}}})', "B", legend="UPS load"),
], 16, 8, h=7, unit="percent", minv=0, maxv=100)
y += 7

# --- Tenant clusters ---------------------------------------------------------------------
row("Tenant clusters (caas)")
stat("Tenant clusters", [target('count(caas_tenantcluster_info)', instant=True)], 0, 3,
     color_mode="none")
stat("Ready", [target('sum(caas_tenantcluster_phase{phase="Ready"})', instant=True),
               target('count(caas_tenantcluster_info) - sum(caas_tenantcluster_phase{phase="Ready"})',
                      "B", instant=True)], 3, 4,
     desc="Tenant clusters in phase Ready, and those that aren't.",
     th=thresholds(("green", None)), text_mode="value_and_name")
panels[-1]["targets"][0]["legendFormat"] = "Ready"
panels[-1]["targets"][1]["legendFormat"] = "Not ready"
panels[-1]["fieldConfig"]["overrides"] = [{"matcher": {"id": "byName", "options": "Not ready"},
                                           "properties": [{"id": "thresholds", "value": thresholds(
                                               ("green", None), ("red", 1))}]}]
stat("Worker VMs", [target('sum(caas_tenantcluster_workers_ready)', instant=True, legend="Ready"),
                    target('sum(caas_tenantcluster_workers_desired)', "B", instant=True, legend="Desired")],
     7, 4, text_mode="value_and_name", color_mode="none")
stat("Nodes Ready, by cluster",
     [target('sum by (cluster)(kube_node_status_condition{condition="Ready",status="true"})',
             instant=True, legend="{{cluster}}")], 11, 6, text_mode="value_and_name", color_mode="none",
     desc="Kubernetes nodes reporting Ready, from each cluster's kube-state-metrics.")
stat("API servers up, by cluster",
     [target('sum by (cluster)(up{job="apiserver"})', instant=True, legend="{{cluster}}")], 17, 7,
     text_mode="value_and_name", th=thresholds(("red", None), ("green", 1)),
     desc="API server endpoints Prometheus can scrape: mgmt's 3 control-plane nodes, and each tenant's API server (served by Kamaji).")
y += 4
table("Tenant clusters", [
    target('max by (tenant, kubernetes_version, vlan, node_subnet, endpoint)(caas_tenantcluster_info)',
           "A", instant=True, fmt="table"),
    target('max by (tenant, phase)(caas_tenantcluster_phase == 1)', "B", instant=True, fmt="table"),
    target('max by (tenant)(caas_tenantcluster_control_plane_replicas)', "C", instant=True, fmt="table"),
    target('max by (tenant)(caas_tenantcluster_workers_ready)', "D", instant=True, fmt="table"),
    target('max by (tenant)(caas_tenantcluster_workers_desired)', "E", instant=True, fmt="table"),
], 0, 15, 7, [
    ("tenant", "Cluster"), ("phase", "Phase"), ("kubernetes_version", "Kubernetes"),
    ("vlan", "VLAN"), ("node_subnet", "Node subnet"), ("endpoint", "API endpoint"),
    ("Value #C", "API servers"), ("Value #D", "Workers ready"), ("Value #E", "Workers wanted"),
], join_field="tenant", overrides=[colored_values("Phase", PHASE_COLORS)],
    desc="caas TenantClusters (kube-state-metrics custom resource metrics on the management cluster).")
panels.append({
    "type": "status-history", "title": "Tenant conditions", "id": nid(), "datasource": DS,
    "gridPos": {"h": 7, "w": 9, "x": 15, "y": y},
    "targets": [target('max by (tenant, condition)(caas_tenantcluster_condition)',
                       legend="{{tenant}} · {{condition}}")],
    "fieldConfig": {"defaults": {"color": {"mode": "thresholds"},
                                 "thresholds": thresholds(("red", None), ("green", 1)),
                                 "mappings": [{"type": "value", "options": {
                                     "0": {"text": "False", "color": "red", "index": 0},
                                     "1": {"text": "True", "color": "green", "index": 1}}}],
                                 "custom": {"lineWidth": 0, "fillOpacity": 80}},
                    "overrides": []},
    "options": {"showValue": "never", "rowHeight": 0.9, "colWidth": 0.9,
                "legend": {"showLegend": False, "displayMode": "list", "placement": "bottom"},
                "tooltip": {"mode": "single", "sort": "none"}},
    "description": "Each caas condition per tenant over time: green True, red False."})
y += 7

# --- Networks ------------------------------------------------------------------------------
row("Networks")
table("Tenant VLANs", [
    target('max by (network, tenant, vlan, node_subnet, gateway, lb_start, lb_end, provider)(caas_network_info)',
           "A", instant=True, fmt="table"),
    target('max by (network, phase)(caas_network_phase == 1)', "B", instant=True, fmt="table"),
    target('max by (network)(caas_network_allow_internet)', "C", instant=True, fmt="table"),
], 0, 15, 6, [
    ("vlan", "VLAN"), ("tenant", "Cluster"), ("node_subnet", "Node subnet"), ("gateway", "Gateway"),
    ("lb_start", "LoadBalancer IPs from"), ("lb_end", "to"), ("provider", "Provider"),
    ("phase", "Phase"), ("Value #C", "Internet"),
], join_field="network", sort=("VLAN", False),
    overrides=[colored_values("Phase", PHASE_COLORS),
               {"matcher": {"id": "byName", "options": "Internet"},
                "properties": [{"id": "mappings", "value": [{"type": "value", "options": {
                    "0": {"text": "blocked", "index": 0}, "1": {"text": "allowed", "index": 1}}}]}]}],
    desc="caas TenantClusterNetworks: one VLAN and subnet per tenant cluster, created in UniFi.")
text("Address plan", """\
| Range | What |
|---|---|
| `192.168.10.20-22` | Management nodes (API VIP `.25`) |
| `172.17.0.0/16` | LoadBalancer IPs on the management cluster, announced to UniFi over BGP |
| `172.17.255.10` | Edge gateway (public apps via Cloudflare Tunnel) |
| `172.17.255.11` | Argo CD — `argocd.hbanglab.com` |
| `172.17.255.20` / `.21` | Prometheus / Grafana |
| `10.100.0.0/16` | Tenant node subnets, one `/24` per VLAN (VLANs 30-33) |

Names under `hbanglab.com` resolve on the LAN only (UniFi DNS, kept by ExternalDNS).
""", 15, 9, 6)
y += 6

# --- Worker VMs ----------------------------------------------------------------------------
row("Worker VMs (Proxmox)")
table("Worker VMs", [
    target('max by (tenant, machine, vmid, proxmox_node, vm_status)(capmox_machine_info)',
           "A", instant=True, fmt="table"),
    target('max by (machine, phase)(capi_machine_phase == 1)', "B", instant=True, fmt="table"),
    target('max by (machine)(capmox_machine_cores)', "C", instant=True, fmt="table"),
    target('max by (machine)(capmox_machine_memory_mib) * 1024 * 1024', "D", instant=True, fmt="table"),
], 0, 18, 7, [
    ("tenant", "Cluster"), ("proxmox_node", "Proxmox node"), ("vmid", "VM ID"),
    ("machine", "Machine"), ("phase", "Phase"), ("vm_status", "VM"), ("Value #C", "Cores"),
    ("Value #D", "Memory"),
], join_field="machine", sort=("VM ID", False),
    overrides=[colored_values("Phase", PHASE_COLORS), unit_override("Memory", "bytes")],
    desc="Cluster API Machines and their ProxmoxMachines (CAPMOX).")
stat("VMs per Proxmox node", [target('count by (proxmox_node)(capmox_machine_info)', instant=True,
                                     legend="{{proxmox_node}}")], 18, 6, h=7,
     text_mode="value_and_name", color_mode="none")
y += 7

# --- Management cluster --------------------------------------------------------------------
row("Management cluster")
timeseries("CPU busy", [target('100 * (1 - avg by (instance)(rate(node_cpu_seconds_total{cluster="mgmt",mode="idle"}[5m])))',
                               legend="{{instance}}")], 0, 8, h=7, unit="percent", minv=0, maxv=100)
timeseries("Memory used", [target('100 * (1 - node_memory_MemAvailable_bytes{cluster="mgmt"} / node_memory_MemTotal_bytes{cluster="mgmt"})',
                                  legend="{{instance}}")], 8, 8, h=7, unit="percent", minv=0, maxv=100)
gauge("Root disk used", [target('100 * (1 - node_filesystem_avail_bytes{cluster="mgmt",mountpoint="/"} / node_filesystem_size_bytes{cluster="mgmt",mountpoint="/"})',
                                legend="{{instance}}", instant=True)], 16, 8, h=7,
      th=thresholds(("green", None), ("orange", 70), ("red", 85)))
y += 7

# --- Platform --------------------------------------------------------------------------------
row("Platform")
stat("Argo CD apps healthy", [
    target('count(argocd_app_info{health_status="Healthy"})', instant=True, legend="Healthy"),
    target('count(argocd_app_info) - count(argocd_app_info{health_status="Healthy"}) or vector(0)', "B",
           instant=True, legend="Not healthy"),
    target('count(argocd_app_info{sync_status!="Synced"}) or vector(0)', "C", instant=True,
           legend="Out of sync")], 0, 6, h=5, text_mode="value_and_name", color_mode="none")
panels[-1]["fieldConfig"]["overrides"] = [
    {"matcher": {"id": "byRegexp", "options": "Not healthy|Out of sync"},
     "properties": [{"id": "color", "value": {"mode": "thresholds"}},
                    {"id": "thresholds", "value": thresholds(("green", None), ("red", 1))}]}]
panels[-1]["options"]["colorMode"] = "value"
table("Argo CD apps needing attention", [
    target('argocd_app_info{health_status!="Healthy"} or argocd_app_info{sync_status!="Synced"}',
           instant=True, fmt="table")], 6, 6, 5,
    [("name", "App"), ("health_status", "Health"), ("sync_status", "Sync")],
    overrides=[colored_values("Health", {"Healthy": "green", "Progressing": "blue", "Degraded": "red",
                                         "Missing": "orange", "Unknown": "orange", "Suspended": "yellow"}),
               colored_values("Sync", {"Synced": "green", "OutOfSync": "orange", "Unknown": "orange"})],
    desc="Empty when every app is Synced and Healthy.")
table("Certificates", [
    target('certmanager_certificate_expiration_timestamp_seconds - time()', instant=True, fmt="table")],
    12, 6, 5, [("name", "Certificate"), ("namespace", "Namespace"), ("Value", "Expires in")],
    sort=("Expires in", False),
    overrides=[unit_override("Expires in", "dtdurations", [
        {"id": "custom.cellOptions", "value": {"type": "color-text"}},
        {"id": "thresholds", "value": thresholds(("red", None), ("orange", 7 * 86400),
                                                 ("green", 21 * 86400))}])],
    desc="cert-manager certificates, soonest expiry first (renewed automatically about 30 days ahead).")
stat("DNS records (ExternalDNS)", [
    target('sum(external_dns_source_endpoints_total)', instant=True, legend="Wanted"),
    target('sum(external_dns_registry_endpoints_total)', "B", instant=True, legend="In UniFi")],
    18, 6, h=5, text_mode="value_and_name", color_mode="none",
    desc="Names ExternalDNS derives from annotated Services, and records it holds in UniFi (A plus TXT ownership).")
y += 5
table("Firing alerts", [
    target('max by (alertname, severity, cluster, namespace)(ALERTS{alertstate="firing", alertname!~"Watchdog|InfoInhibitor"})',
           instant=True, fmt="table")], 0, 24, 6,
    [("alertname", "Alert"), ("severity", "Severity"), ("cluster", "Cluster"), ("namespace", "Namespace")],
    overrides=[colored_values("Severity", {"critical": "red", "warning": "orange", "info": "blue"})],
    desc="Alerts firing now, across all clusters (Watchdog left out: it always fires).")
y += 6

dashboard = {
    "uid": "homelab-overview",
    "title": "Homelab",
    "description": "Power, tenant clusters, VLANs, VMs and platform health at a glance.",
    "tags": ["homelab"],
    "timezone": "browser",
    "editable": True,
    "graphTooltip": 1,
    "refresh": "30s",
    "schemaVersion": 39,
    "time": {"from": "now-6h", "to": "now"},
    "templating": {"list": []},
    "annotations": {"list": []},
    "links": [],
    "panels": panels,
}
json.dump(dashboard, open(sys.argv[1], "w"), indent=2)
print(f"{len(panels)} panels")
