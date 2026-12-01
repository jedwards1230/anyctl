# anyctl-mcp Helm chart

Deploys [`anyctl`](https://github.com/jedwards1230/anyctl)'s MCP server over
streamable-HTTP so it is network-reachable in a cluster (e.g. to be federated by
an MCP gateway).

The image bundles the 1Password `op` CLI; anyctl resolves `op://` secret refs at
call time using an `OP_SERVICE_ACCOUNT_TOKEN`.

## Quick start

`anyctl mcp --http` is secure by default: a non-loopback bind (this chart
always binds `:9000`, i.e. every interface) refuses to start without a bearer
token, so `mcp.auth.enabled` (with a token source) or `mcp.allowUnauthenticated`
must be set — the chart does not pick a default for you.

```bash
helm install anyctl-mcp oci://ghcr.io/jedwards1230/charts/anyctl-mcp \
  --set auth.existingSecret.name=anyctl-op-token \
  --set mcp.auth.enabled=true \
  --set mcp.auth.existingSecret.name=anyctl-mcp-auth-token \
  --set-file config.profileYaml=profile.yaml
```

## Key values

| Key | Default | Purpose |
|-----|---------|---------|
| `mcp.http` | `:9000` | listen address for `anyctl mcp --http` |
| `mcp.readOnly` | `false` | `--read-only`: expose read tools only |
| `mcp.services` | `[]` | `--service` allowlist (empty = all) |
| `mcp.auth.enabled` | `false` | require `Authorization: Bearer <token>` on `/mcp` (transport-layer access control) |
| `mcp.auth.existingSecret.name` | `""` | Secret holding the bearer token (required when `mcp.auth.enabled`) |
| `mcp.auth.existingSecret.key` | `token` | key within that Secret |
| `mcp.allowUnauthenticated` | `false` | `--allow-unauthenticated`: explicit opt-out of the bearer-token requirement (use only when NetworkPolicy/an upstream gateway is the sole intended boundary) |
| `config.profileYaml` | `""` | per-env binding (base_url + op:// refs) → `/config/profile.yaml` |
| `config.configYaml` | `""` | optional `/config/config.yaml` |
| `config.servicesYaml` | `{}` | map of service-name → **unindented** manifest YAML; each entry mounts as `/config/services/<name>.yaml`. REQUIRED for the pod to expose any tools (anyctl ships no built-in services; empty ⇒ zero tools) unless an installed catalog supplies them. Values must be unindented — the template indents them for the ConfigMap. Example: `servicesYaml: {httpbin: "name: httpbin\n..."}` |
| `auth.existingSecret.name` | `""` | Secret holding the op service-account token (omit if no `op://` refs are used) |
| `auth.existingSecret.key` | `token` | key within that Secret |
| `extraEnv` | `[]` | raw Kubernetes `EnvVar` entries (`name` + `value` or `valueFrom`) appended after the chart-managed env on the MCP container, e.g. `OTEL_*` for tracing (see [OpenTelemetry tracing](#opentelemetry-tracing)). Naming `auth.env` (default `OP_SERVICE_ACCOUNT_TOKEN`) or `ANYCTL_MCP_AUTH_TOKEN` is a render error |
| `envFrom` | `[]` | extra `envFrom` sources (`configMapRef` / `secretRef`); chart-managed `env` wins on conflict |
| `extraObjects` | `[]` | extra manifests (objects or YAML strings, rendered through `tpl`) shipped with the release, e.g. the ExternalSecret that creates the Secrets above (see [Secrets](#secrets)) |
| `ingress.enabled` | `false` | expose via Ingress |
| `networkPolicy.enabled` | `false` | render a NetworkPolicy selecting the MCP pod |
| `networkPolicy.ingress.from` | `[]` | NetworkPolicyPeer entries allowed to reach the MCP port (empty = default-deny ingress) |
| `networkPolicy.egress.enabled` | `false` | also restrict egress (adds `Egress` to `policyTypes`) |
| `networkPolicy.egress.rules` | `[]` | raw egress rule objects (empty while enabled = default-deny egress) |

anyctl ships no built-in services, so a pod exposes tools only for the manifests
you supply via `config.servicesYaml` (or an installed catalog); `profile.yaml`
(and optional `config.yaml`) then bind them.

## Access boundaries

Two independent, composable boundaries guard the endpoint:

1. **NetworkPolicy** (`networkPolicy.enabled`, default off) — restricts *which
   peers* can reach the port at the network layer (see below).
2. **Bearer-token auth** (`mcp.auth.enabled`) — an app-layer check that requires
   `Authorization: Bearer <token>` on `/mcp` (see [Endpoint authentication](#endpoint-authentication-bearer-token)).

Bearer-token auth is **required, not opt-in**, because this chart's `mcp.http`
is a bare-port bind (non-loopback): `anyctl mcp` refuses to start unless
`mcp.auth.enabled` (with a token source) is set, or `mcp.allowUnauthenticated`
explicitly accepts an unauthenticated deploy (e.g. when NetworkPolicy or an
upstream gateway is the sole intended boundary). NetworkPolicy stays opt-in
and composes with either choice.

These are transport-/network-layer access control (*who may reach the endpoint at
all*), not per-tool policy gating — anyctl stays an unopinionated executor.
`GET /healthz` is always unauthenticated so liveness/readiness probes work.

### NetworkPolicy

In any cluster that supports NetworkPolicy, enable
`networkPolicy.enabled` and list only the peers that should reach it (e.g. an
MCP gateway). With `networkPolicy.enabled=true` and an empty
`networkPolicy.ingress.from`, the pod is default-deny ingress (no source may
reach it). Example allowing only your gateway's pods (substitute its real
labels):

```yaml
networkPolicy:
  enabled: true
  ingress:
    from:
      - podSelector:
          matchLabels:
            app.kubernetes.io/name: <your-gateway>
```

The pod also runs with `seccompProfile: RuntimeDefault` at both the pod and
container level, alongside the existing non-root / read-only-rootfs /
drop-ALL-capabilities hardening.

### Restricting egress

Egress is **unrestricted by default**. Because the pod holds an
`OP_SERVICE_ACCOUNT_TOKEN`, restricting where it can connect limits the
exfiltration path if it's ever compromised. Enable `networkPolicy.egress.enabled`
and supply raw Kubernetes NetworkPolicy egress rules (objects with `to:` and
`ports:` keys) for exactly what it needs — typically DNS, your LAN/service CIDR,
and 443 out to 1Password (so `op` can resolve refs). With
`networkPolicy.egress.enabled=true` and empty `egress.rules`, the pod is
default-deny egress.

```yaml
networkPolicy:
  enabled: true
  egress:
    enabled: true
    rules:
      # DNS to the cluster resolver
      - to:
          - namespaceSelector:
              matchLabels:
                kubernetes.io/metadata.name: kube-system
        ports:
          - { port: 53, protocol: UDP }
          - { port: 53, protocol: TCP }
      # LAN service hosts
      - to:
          - ipBlock: { cidr: 10.0.0.0/24 }
      # 443 out (1Password.com for op:// resolution)
      - to:
          - ipBlock: { cidr: 0.0.0.0/0, except: [10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16] }
        ports:
          - { port: 443, protocol: TCP }
```

## Endpoint authentication (bearer token)

`mcp.auth.enabled` adds an app-layer boundary: every request to `/mcp`
must carry `Authorization: Bearer <token>`; missing/invalid tokens get `401`
(compared in constant time). `GET /healthz` is never authenticated. Since
`mcp.http` is a non-loopback bind, `anyctl mcp` itself now requires this (or
`mcp.allowUnauthenticated`) to start — leaving `mcp.auth.enabled` at its
default `false` without also setting `mcp.allowUnauthenticated` makes the
container CrashLoop with an actionable error, not a silently-unauthenticated
deploy.

Supply the token from a Secret:

```yaml
mcp:
  auth:
    enabled: true
    existingSecret:
      name: anyctl-mcp-bearer   # key "token" by default
```

Enabling `mcp.auth.enabled` without `mcp.auth.existingSecret.name` is a hard
render error (fail-closed) rather than a silently-unauthenticated deploy. The
token is injected as the `ANYCTL_MCP_AUTH_TOKEN` env var — never passed on argv.

## Secrets

The chart never creates Secrets itself: both credentials (the op
service-account token under `auth.*` and the bearer token under `mcp.auth.*`)
are read from existing Kubernetes Secrets by name and key. Create them with
whatever you already use — `kubectl create secret`, External Secrets Operator,
Sealed Secrets, SOPS, the 1Password operator — or ship the resource that
creates them with the release via `extraObjects`. For example, with External
Secrets Operator:

```yaml
mcp:
  auth:
    enabled: true
    existingSecret:
      name: anyctl-mcp-bearer
extraObjects:
  - apiVersion: external-secrets.io/v1
    kind: ExternalSecret
    metadata:
      name: anyctl-mcp-bearer
    spec:
      secretStoreRef: { kind: ClusterSecretStore, name: <your-store> }
      target: { name: anyctl-mcp-bearer }
      data:
        - secretKey: token
          remoteRef: { key: <path/to/bearer-token> }
```

Each entry is either a manifest object or a YAML string, and both are rendered
through `tpl`, so the string form can use the chart's helpers (e.g.
`{{ include "anyctl-mcp.labels" . | nindent 4 }}` under `metadata.labels`).
Because every entry goes through `tpl`, a literal `{{ ... }}` that the target
resource needs (e.g. an ExternalSecret `spec.target.template` using
`{{ .username }}`) must be escaped so Helm leaves it alone:
``{{`{{ .username }}`}}``.

## Upgrading from `onePasswordItem`

Earlier chart versions rendered `OnePasswordItem` resources from
`auth.onePasswordItem` and `mcp.auth.onePasswordItem`. Those keys are gone, and
setting either one now fails the render. Simply deleting them would let Helm
prune the old `OnePasswordItem` resources on upgrade, which can delete the
`<fullname>-op-token` and `<fullname>-mcp-auth-token` Secrets the pod reads.
Instead, in the same upgrade:

1. Point the chart at the existing Secrets, keeping the key you used before
   (the old default was `token`):

   ```yaml
   auth:
     existingSecret: { name: <fullname>-op-token, key: token }
   mcp:
     auth:
       existingSecret: { name: <fullname>-mcp-auth-token, key: token }
   ```

2. Keep shipping the `OnePasswordItem` resources via `extraObjects`, with the
   same names and item paths, so nothing is pruned or recreated:

   ```yaml
   extraObjects:
     - |
       apiVersion: onepassword.com/v1
       kind: OnePasswordItem
       metadata:
         name: {{ include "anyctl-mcp.fullname" . }}-op-token
         labels:
           {{- include "anyctl-mcp.labels" . | nindent 4 }}
       spec:
         itemPath: "<old auth.onePasswordItem.itemPath>"
     # ...and the same for -mcp-auth-token with the old mcp.auth itemPath
   ```

Once the Secrets are managed some other way, the `extraObjects` entries can go.

## OpenTelemetry tracing

`anyctl` emits one span per MCP tool call (named `<svc>_<command>`), but only
when `OTEL_EXPORTER_OTLP_ENDPOINT` (or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`) is
set; it also honours `OTEL_SERVICE_NAME` and `OTEL_EXPORTER_OTLP_PROTOCOL`
(`grpc` or `http/protobuf`). Pass them with `extraEnv`:

```yaml
extraEnv:
  - name: OTEL_EXPORTER_OTLP_ENDPOINT
    value: http://otel-collector.observability.svc:4317
  - name: OTEL_EXPORTER_OTLP_PROTOCOL
    value: grpc
  - name: OTEL_SERVICE_NAME
    value: anyctl-mcp
```

Entries are rendered as-is, so `valueFrom` (e.g. a `secretKeyRef` for OTLP auth
headers) works too. `extraEnv` may not set `auth.env` (default
`OP_SERVICE_ACCOUNT_TOKEN`) or `ANYCTL_MCP_AUTH_TOKEN`: those carry credentials
and are managed by `auth.*` / `mcp.auth.*`, so a duplicate is a hard render
error rather than a silent override. Only traces are covered; the server has no
`/metrics` endpoint.

If you restrict egress (`networkPolicy.egress.enabled`), add a rule for the
collector as well, or the spans are silently dropped.

## Federating into an MCP gateway

Register the server with your MCP gateway (e.g. ContextForge, with
`transport: STREAMABLEHTTP`) as a streamable-HTTP upstream pointing at
`http://<fullname>.<ns>.svc:9000/mcp` (the endpoint printed by the
release notes; `<fullname>` is the release name, or `<release>-anyctl-mcp`
when the release name doesn't already contain `anyctl-mcp`). When
`mcp.auth.enabled` is set, configure the gateway with the matching bearer token
(an `Authorization: Bearer <token>` header) so it can reach the endpoint.
