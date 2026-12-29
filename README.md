# anyctl

A single, manifest-driven CLI for HTTP/RPC service APIs. **A service is one YAML
file** — the binary knows nothing service-specific, so adding or removing a
service is a manifest edit, never a recompile. Run it at a shell, or expose the
same services to an AI agent as typed MCP tools — from one config.

## Why anyctl

**YAML in → CLI *and* agent tools out.** One manifest gives you both a shell
command and a typed MCP tool for every service command — no per-service MCP
server to write. The agent surface is safe by construction: a dry-run on every
tool, secret redaction, a mutation audit log, `--read-only`, and `--service`
scoping.

**The manifest/profile split is a trust boundary.** Manifests — and the catalogs
that bundle them — carry no endpoints and no credentials, so a shared catalog is
*inert* until your own `profile.yaml` binds it to a host. You can distribute
service definitions without distributing access; no signing needed.

**One binary instead of a pile of wrappers.** It replaces the per-service
`curl`/`jq`/auth/pagination scripts that accrete around every API with one
static Go binary that's Unix-native — stdout is data, stderr is diagnostics,
exit codes are real.

## Install

```sh
go install github.com/jedwards1230/anyctl@latest   # or grab a static binary from Releases
anyctl self-update            # update in place to the latest release (sha256-verified)
anyctl self-update --check    # report current vs latest, download nothing
```

## Quick start

The fastest way to see it work needs no LAN and no secrets — the
[`examples/quickstart/`](examples/quickstart/) config binds one hand-written
manifest to the public, no-auth [httpbin.org](https://httpbin.org):

```sh
export ANYCTL_CONFIG_DIR="$PWD/examples/quickstart"
anyctl svc httpbin get                # a real request against httpbin.org
anyctl lint --strict httpbin          # confirm httpbin's base_url is bound
```

Then set up your own config dir. anyctl ships **no built-in services**, so the
first step is always to *give it one* — scaffold a starter manifest (below) or
`anyctl catalog add` a catalog:

```sh
anyctl init                           # provision ~/.config/anyctl

# 1. scaffold a starter manifest into your config dir
anyctl init radarr --auth header-key -o ~/.config/anyctl/services/radarr.yaml

# 2. bind radarr's base_url + secret ref in ~/.config/anyctl/profile.yaml
#    (see "Manifests & profiles" below)

# 3. verify, then run
anyctl lint --strict radarr           # confirm radarr's base_url + secret are bound
anyctl svc radarr status --dry-run    # preview the resolved request, send nothing
anyctl svc radarr status              # the live request, once base_url is a real host
```

With nothing configured, `anyctl list` prints a short hint on how to get started.

## Manifests & profiles

A **manifest** is *portable*: it declares what a service is (commands, auth
strategy, secret slots) and is identical for everyone. It carries **no**
endpoint or credentials.

```yaml
# a portable manifest — identical for every user
name: radarr
env_prefix: RADARR
auth: { strategy: header-key, header: X-Api-Key, value: "{secret.api_key}" }
secrets:
  api_key: { env: RADARR_API_KEY }   # slot declared; bound in profile.yaml
commands:
  list: { method: GET, path: /api/v3/movie }
```

Your **`profile.yaml`** binds each service to *this* machine — its `base_url`
and secret refs:

```yaml
version: 1
services:
  radarr:
    base_url: https://movies.example.com
    secrets:
      api_key: { ref: "op://vault/Radarr/api_key" }
```

That split is the whole model. Binding lives **only** in `profile.yaml` (or a
`<PREFIX>_URL` / `<PREFIX>_<SECRET>` env override, which wins over the profile).
A manifest that carries a `base_url` or secret `ref` is rejected by `anyctl lint`
— it points you at the profile slot to use instead.

Every manifest field is otherwise closed — an unknown key at any depth fails
`anyctl lint` (exit 2). Normal commands still load such a manifest, printing a
one-line warning that names the ignored key, so a stray key never breaks them.
The one exception is a reserved `annotations:` map (top-level and per-command):
free-form consumer metadata that lets you annotate a manifest without forking it.
anyctl never validates or reads it, and it never affects execution.

```yaml
name: radarr
annotations:
  owner: platform-team
  tags: [media, critical]
```

### Deny rules

A manifest can refuse specific request paths while leaving the rest of the
service open, including its generic verbs. Jellyfin is the motivating case:
`get` should stay available to agents, but `GET /Auth/Keys` returns every API
key's secret.

```yaml
name: jellyfin
deny:
  - methods: [GET]                 # omitted, empty or ["*"] = every method
    paths: ["/Auth/Keys/**"]       # /Auth/Keys and everything below it
    reason: returns every API key's secret
  - methods: [POST]
    paths: [/System/Restart, /System/Shutdown]
```

A request whose method is listed (case-insensitive) and whose path matches any
of a rule's `paths` is refused **before anything is sent**. The refusal applies
to every request the service makes: generic verbs, named commands (including a
templated path such as `/{arg.0}` that expands to a denied one), and each
`steps:` request in a pipeline. A pipeline's `on_error:` fallback never runs
for a refused step. Every redirect hop is checked too, under the hop's own
method: a 3xx from an allowed path that points at a denied one is refused before
the redirect is followed. A hop is matched by its full path and, when it stays
on the `base_url` host under the `base_url` path prefix, by its path relative to
that prefix. The CLI and the MCP server behave the same way:

- The CLI exits **7** with `request denied by manifest deny rule: GET /Auth/Keys
  matches "/Auth/Keys/**" (nothing was sent): returns every API key's secret`.
- An MCP tool call returns an error result with structured class `denied` and
  the same message.
- `--dry-run` (and the MCP `dry_run` argument) reports the same refusal and
  exit code. For a pipeline, `--dry-run` checks each step whose path has no
  template tokens; a templated step path is checked when the step runs. A
  `{secret.X}` in a path is a placeholder during a dry-run, so a rule that
  depends on the secret's own value is decided when the request is made.

**What is matched.** The rule matches the request path relative to `base_url`,
after template substitution. Before matching, anyctl normalizes the path so
that alternate spellings of a denied path still match:

- the query string and fragment are dropped;
- percent-encoding is decoded, repeatedly (`%2F`, `%2e%2e` and a double-encoded
  `%252F` all decode);
- a backslash counts as a slash;
- duplicate slashes collapse, `.` and `..` segments resolve (`..` stops at the
  root), and a trailing slash is removed.

**Globs.** Patterns are written in that normalized form: a leading `/`, no
trailing slash, and no empty, `.` or `..` segments. They are matched one segment
at a time:

| Pattern | Matches |
|---|---|
| `/Auth/Keys` | exactly `/Auth/Keys` |
| `/Items/*` | one segment below `/Items` (`/Items/42`), not `/Items` or `/Items/42/x` |
| `/Items/*.json` | `*` also works inside a segment |
| `/Auth/Keys/**` | `/Auth/Keys` and everything below it |
| `/**` | every path |

A pattern may not contain `?`, `#`, `%`, `\` or `{}`. Matching runs on the
decoded path without its query string, so a pattern with any of those could
never match, and `anyctl lint` rejects it.

**Case.** By default a path matches case-insensitively. Many backends, including
ASP.NET apps such as Jellyfin and the *arr family, route case-insensitively, so
a case-sensitive rule could be bypassed by asking for `/auth/keys`. Set
`case_sensitive: true` on a rule to match exact case.

**Validation.** `anyctl lint`, `catalog validate` and `catalog add` check the
block's shape and every glob. A malformed rule found at call time fails the
call with exit 2; anyctl never treats it as "allow". `deny:` applies to the
`http` transport only; it is rejected on a `jsonrpc-ws` service.

**Scope.** A deny rule is a guardrail for what anyctl's callers, usually MCP
agents, can request, redirect hops included. It does not protect against anyone
who can edit the config dir: a local `services/` override can replace the
manifest. Two kinds of request are outside the rules: the OAuth2 token request
(to `token_url`) and the `doctor` reachability probe, since neither is a request
to a service path.

**Redirect credentials.** This applies whether or not a service has deny rules.
A redirect to a different host (host and port) drops the request's credentials:
the auth header and any header carrying a resolved secret, such as a
`header-key` strategy's `X-Api-Key`. Go's HTTP client drops only `Authorization`
and cookies on its own.

**Older binaries.** anyctl versions released before deny rules existed treat
`deny:` as an unknown key. They print a warning and ignore it, and `lint` /
`catalog add` reject the manifest. Upgrade the binary before relying on a deny
rule.

### Templates and encoding

Request fields (`path`, `query`, `headers`, `body`, `params`, auth values) take
`{argN}` / `{arg.N}` (positional args), `{name}` (a service var),
`{secret.X}`, and `{env.X}`. Substitution is **raw** by default, which is what a
passthrough command wants (`path: "{arg.0}"` taking a whole `/api/v3/movie`).
When an arg is a *value*, add an encoding filter so spaces and reserved
characters can't break the URL or inject extra parameters:

| Syntax | Encodes with | `"the matrix"` / `"library/nginx"` becomes |
|---|---|---|
| `{arg0}` | nothing (raw) | `the matrix` / `library/nginx` |
| `{arg0\|query}` | `url.QueryEscape` — for a query-string value | `the+matrix` / `library%2Fnginx` |
| `{arg0\|path}` | `url.PathEscape` — for one path segment | `the%20matrix` / `library%2Fnginx` |
| `{arg0\|path\|path}` | filters chain left to right | `the%2520matrix` / `library%252Fnginx` |

```yaml
commands:
  lookup: { method: GET, path: /api/v3/movie/lookup, query: "term={arg0|query}" }
  artifacts: { method: GET, path: "/projects/{arg0|path}/repositories/{arg1|path|path}/artifacts" }
```

Filters work on any token (`{secret.api_key|query}`, `{region|path}`). The set is
closed — an unknown filter fails `anyctl lint`.

Expansion makes one pass, so an argument's value is never expanded itself. The
CLI's generic verbs (`svc <name> post …`) are templates too, and a body starting
with `@` names a file to send. The MCP server's generic-verb tools are not: what
the caller passes is sent as given (see [MCP server](#mcp-server)).

`--dry-run` resolves no secrets. In the URL it shows args and vars filled in,
`{secret.X}` as `<redacted>`, and `{env.X}` as written. Declare credentials
under `secrets:` rather than reading them with `{env.X}`: only secret values are
redacted from verbose output and errors.

Config lives under `$XDG_CONFIG_HOME/anyctl` (or `~/.config/anyctl`); override
with `ANYCTL_CONFIG_DIR` or `--config-dir`:

```
~/.config/anyctl/
├── config.yaml     # global defaults + secret providers
├── profile.yaml    # per-machine binding (base_url + secret refs)
├── services/       # optional: local overrides or new services
└── catalogs/       # optional: installed named catalogs
```

The [`examples/`](examples/) dir has three ready-to-try configs:
[`quickstart/`](examples/quickstart/) (one no-auth local service, runs as-is),
[`full/`](examples/full/) (an installed reference catalog + a profile binding its
two services to placeholder hosts), and [`catalog/`](examples/catalog/) (a
reference third-party catalog).

## Commands

```sh
anyctl list                           # every service + its origin (local / override / catalog:<name>)
anyctl svc radarr list                # run a named command
anyctl svc radarr list --filter 'length'   # gojq filter the output
anyctl svc radarr list --dry-run      # preview the request, send nothing, resolve no secret
anyctl svc tdarr get /api/v2/status   # generic verb passthrough (get/post/put/patch/delete)
anyctl s radarr list                  # `s` is shorthand for `svc`

anyctl doctor                         # probe each service's reachability
anyctl lint                           # validate every manifest's schema
anyctl lint --strict                  # also require completeness (bound base_url + secrets)
anyctl init myservice --auth bearer -o services/myservice.yaml   # scaffold a starter manifest
anyctl schema > manifest.schema.json  # JSON Schema for editor completion/validation
```

Service commands live under `svc` (aliased `s`) so a user-defined service can
never collide with a built-in like `list` or `doctor`.

A success response with an empty (or whitespace-only) body, such as HTTP 204 No
Content from a write, is a success: in `json` mode anyctl prints `null` (an
empty line in `scalar` mode, nothing in `raw` mode) and exits 0, without running
the command's filter, since there is no document to filter. The MCP face returns
the same `null` text and a `null` structured result. For a paginated command,
an empty page body ends pagination, the same way an empty page array does. A malformed non-empty body
still fails with exit 6, and a non-2xx status with exit 4.

## MCP server

`anyctl mcp` exposes every command as a tool over stdio (default) or
streamable-HTTP (`anyctl mcp --http :9000`, endpoint `/mcp`, `GET /healthz`
probe). The HTTP transport is stateless: `/mcp` takes POST only (GET/DELETE
answer 405), issues no `Mcp-Session-Id`, and serves both legacy
`initialize`-negotiated clients and the sessionless 2026-07-28 revision. It also exposes the generic verbs (`<svc>_get/_post/…`, `<svc>_call`)
so an agent gets the full write surface; `--read-only` drops the write verbs and
`--service` restricts to named services.

A named-command tool takes `arg0…argN`, `filter`, `raw`, and `dry_run`. A
single-request HTTP command also takes `query` (an extra URL-encoded query
string appended to the manifest's, like the CLI's `--query`), and a paginated
command (`cursor` / `page-number` / `page-until-short`) takes `limit` (stops
paging at N items and sends `limit=N`, like `--limit`). The generic verb tools'
path example comes from the service's own commands.

Everything an MCP caller passes is literal data. `{secret.X}`, `{env.X}` and
other braces in a verb's `path`, `query`, `body`, `method` or `params`, or in a
command's arguments, are sent as typed, and a body starting with `@` is sent
rather than read as a file. Only the manifest's own templates expand.
The same goes for arguments passed through `<svc>_show` and `<svc>_preview`.

Each service with a named read command also has `<svc>_show`, which opens an
[MCP Apps](https://github.com/modelcontextprotocol/ext-apps) result View: a universal
HTML view a supporting host renders inline. It takes the name of a read tool and its
arguments, and returns that tool's own result, so other hosts still get the plain text.
Only this tool opens the View. The read tools themselves don't, since a model also calls
them for its own work. It is read-only, runs only this service's named read commands
(not `<svc>_get`, which can read any path), and is left out when a manifest command is
called `show`. In a gateway that allows tools by name, `<svc>_show` gives access to all
of the service's named read commands.

The View needs no configuration: the result's shape picks the layout (fields, sections,
tables, chips), and field names and values pick labels, units, dates and health colors.
A long list of repeating rows (a log, a usage report) opens grouped, with a total per
group that opens its rows; a list of named things opens as a table with a filter,
sorting and a column picker. Each has a button for the other when the rows can be
grouped. Totals cover the rows in the result, and the View says so when the result
reports more. A row's details leave out its ids, which the JSON button still shows.

A command can adjust that with an optional `ui:` hint block: `view`, `columns`,
`primary`, `badges`, `sort`, and the hints below.

| Hint | Effect |
|---|---|
| `drilldown: <command>` | Opening a row calls this single-request read command of the same service, which takes one argument: the row's `id`. |
| `drilldown_by: <field>` | Pass this field instead of `id`, for a command that looks things up by name or SKU. If the value goes in that command's path, use `{arg0\|path}` so a `/` or `?` in it stays one segment. |
| `rows: <path>` | The other hints describe the list at this dotted path (`items`, `data.items`), not the object around it. |
| `summary: { by: <field>, sum: <field> }` | Open grouped by one field, adding up another. Leave either out to let the View pick. |

```yaml
commands:
  usage:
    method: GET
    path: /usage            # -> {"total": 40, "rows": [{"team": "a", "cost": 1.2}, ...]}
    ui: { rows: rows, summary: { by: team, sum: cost } }
```

`view` forces `table`, `record` or `tree`, or asks for one of three layouts for a list
that need to know which fields to use:

| Layout | Shows | Hints |
|---|---|---|
| `view: grid` | A picture per row, with its name | `image: <field>`, the picture's https address (required). `dim_unless: <field>` sets back and counts the rows where that field is false, 0 or empty. |
| `view: capacity` | How full each row is, problems and nearly full ones first | `total: <field>` and either `free: <field>` or `used: <field>`, numbers in the same unit. `warn_above: <percent>` (default 80). |
| `view: presence` | Which rows are online, the ones that aren't first | `online: <field>`, true/false or a status word (required). `since: <field>`, when an offline row was last seen. |

In all three, `primary` names the row, `columns` adds fields next to it, `sort` sets the
order, a row opens all its fields, and a button shows the plain table. A result without
the named fields (from a caller's own `filter`) falls back to its shape.

```yaml
image_hosts: [images.example.com]   # hosts ui.image may load from; default none
commands:
  films:
    method: GET
    path: /films
    ui: { view: grid, image: poster, primary: title, columns: [year], dim_unless: has_file }
  pools:
    method: GET
    path: /pools
    ui: { view: capacity, total: size_gb, free: free_gb }
  devices:
    method: GET
    path: /devices
    ui: { view: presence, online: online, since: last_seen, columns: [os] }
```

A picture is loaded only over https from a host in the service's `image_hosts`: exact
names, no wildcards or ports. Others get a placeholder, and the browser console names
the missing host. All services share one View, so it declares every listed host to the MCP host, but
each result loads only from its own service's. Whoever runs a listed host sees the
viewer's IP address and which pictures are opened.

anyctl versions before a hint or `view` value reject a manifest that has it, so update
every host before a catalog uses it.

### Preview a write

Each service with a write tool also has `<svc>_preview`. It takes the name of a write
tool and the arguments you would give it, and returns the request without sending it.
For a PUT, PATCH or DELETE it first reads the same path with a plain GET, and shows
what would change next to the current values, and which fields a PUT leaves out. When
that isn't possible it says why and shows just the request.

It is marked read-only, so hosts don't ask before running it. In a host with MCP Apps
the preview has a button that calls the write tool with exactly those arguments, and
the host asks for approval as usual. The app looks again before sending and stops when
the record changed, sends once per press, and reports a lost answer as unknown. When a
chat is reopened it reads the record again, and where there is nothing to read it warns
that sending twice repeats the write. Each write tool it can preview names it in its
description. The app uses plain words; the text result has the technical cause.

- Credentials are never resolved for the request shown: they read `<redacted>`, and
  `{env.X}` stays as written. Current values of fields named like a credential
  (`password`, `api_key`, `token`, …) are masked.
- [Deny rules](#deny-rules) apply to the write and to the read.
- Multi-step commands have no preview, since their later requests depend on earlier
  answers. `--read-only` has no write tools, so it has no preview tool either.
- The preview tool reads whatever path the write names. In a gateway that allows tools
  by name, give it to callers who may also use `<svc>_get`.

A service, or one command, can say how to find the record:

```yaml
preview:
  unwrap: result      # the record is inside {"result": {...}}; a dotted path
  read_back: false    # never GET the path first (for APIs where that has an effect);
                      # true also reads it for a POST
```

anyctl versions before this hint reject a manifest that has it, so update every host
before a catalog uses it.

**Security:** a `--http` bind to loopback is unauthenticated (network
reachability is the boundary). A bind to any non-loopback address *refuses to
start* without a bearer token (`--auth-token-file` or `ANYCTL_MCP_AUTH_TOKEN`,
constant-time compared) unless `--allow-unauthenticated` opts out. The
[`anyctl-mcp` chart](deploy/helm/anyctl-mcp) adds an opt-in NetworkPolicy.

## Catalogs

A **catalog** is a bundle of portable manifests you install into
`catalogs/<name>/`, published as a git repo (any forge: GitHub, Forgejo,
Codeberg, GitLab, …) or a local directory. **Git is the default distribution
path.**

Every catalog source carries a required **`anyctl-catalog.yaml`** index at its
root — the identity record that makes it installable:

```yaml
# anyctl-catalog.yaml
name: my-catalog                 # required; the default install name (^[a-z0-9][a-z0-9_-]*$)
description: what this provides  # required; a one-line summary
version: "1.0.0"                 # optional, informational
homepage: https://git.example/you/my-catalog   # optional
manifests:                       # optional — omit to auto-glob every top-level *.yaml
  - uptime.yaml                  # …or list members to curate + order them
  - inventory.yaml
```

```sh
anyctl catalog add https://git.example/you/my-catalog.git         # install from any git host
anyctl catalog add https://git.example/team/cat.git --ref v1.2    # …pinned to a ref
anyctl catalog add https://git.example/org/infra.git --path anyctl-catalog  # …from a repo subdir
anyctl catalog add ./my-manifests                                 # …or a local dir
anyctl catalog add ./openapi.json --openapi                       # …or from an OpenAPI 3.x doc (no index needed)
anyctl catalog list                                               # name, version, services, pinned commit, source
anyctl catalog info <name>                                        # one catalog's full detail + its services
anyctl catalog update [name...]                                   # re-fetch (variadic; all if none named)
anyctl catalog remove <name>
```

The install name is `--name`, else the index's `name`. Get the index schema for
editor validation with `anyctl schema catalog`.

**Resolution precedence (highest wins):** local `services/<name>.yaml` >
installed catalog. There is no built-in floor — with neither present, a config
has no services. Two installed catalogs may share a service name; the bare name
then becomes ambiguous and you address each as `<catalog>:<service>`.

A catalog carries no endpoints or credentials, so it's **inert until your
profile binds it** — that's why catalogs need no signing. `catalog add`
validates the index and every member manifest against the schema + portability
rule before writing anything; a git source is pinned to its commit SHA for
reproducibility. When a repo keeps its catalog in a subdirectory, pass `--path
<subdir>` to install from there (the index must live in that subdir) — the
subdir is recorded so `catalog update` re-fetches from the same place. `--path`
is git-only and must stay within the repo (no absolute path, no `..`).

**Publishing your own:** push a repo with an `anyctl-catalog.yaml` index plus
your manifests. Check it against anyctl's contract before anyone installs it:

```sh
anyctl catalog validate ./my-catalog   # read-only: index + schema + portability check, exit 2 on failure
```

Wire that into CI with the bundled composite action
(`jedwards1230/anyctl/.github/actions/validate-catalog@v0.21.0`, pinned to a
[release tag](https://github.com/jedwards1230/anyctl/releases)).
[`examples/catalog/`](examples/catalog/) is a minimal reference catalog.

### Private catalogs over SSH

A private catalog installs over SSH — `git@host:you/cat.git` (scp-style) or
`ssh://git@host/you/cat.git`. anyctl runs system `git`, so SSH auth defers
entirely to your environment: `~/.ssh/config` (host, user, `IdentityFile`) and a
running `ssh-agent`. Set up a key with your forge's normal flow — GitHub deploy
keys or a user SSH key, and the Forgejo/Codeberg/GitLab equivalents (a repo
deploy key or an account SSH key).

anyctl sets `GIT_TERMINAL_PROMPT=0`, so git **never hangs on a prompt** and fails
closed instead. A consequence: a **passphrase-protected key needs a loaded
`ssh-agent`** (`ssh-add ~/.ssh/id_ed25519`) — with no agent, git can't read the
passphrase non-interactively and the add fails cleanly rather than blocking.

Triage `Permission denied (publickey)`:

- `ssh -T git@host` — confirm the key authenticates to the forge at all.
- `ssh-add -l` — confirm the right key is loaded in the agent.
- Check `~/.ssh/config` maps the host to the intended `IdentityFile`/user.
- Confirm the (deploy) key is authorized for *that* repo on the forge.

HTTPS with a token (PAT) is **not yet supported** — tracked in
[#63](https://github.com/jedwards1230/anyctl/issues/63). Use SSH for private
catalogs today.

## Secrets

Secrets are always **references** resolved at call time — a manifest stores
`op://vault/item/field`, never a value, and resolved secrets never appear in
argv or logs.

**Zero-dependency default — env override.** The simplest path needs no external
tool at all: with `env_override` on, a `<PREFIX>_<SECRET>` env var is used
verbatim and skips resolution entirely (`<PREFIX>` is the service's `env_prefix`,
`<SECRET>` the slot name — e.g. `RADARR_API_KEY`). Ideal for CI, containers, and
Kubernetes/Docker secret env.

**Providers** cover everything else. `config.yaml` declares them, dispatched by a
ref's URI scheme:

```yaml
secrets:
  env_override: true            # <PREFIX>_<SECRET> env skips resolution
  providers:
    # 1Password (op://…) — the default; item idioms + optional service-account token.
    onepassword:
      scheme: op
      command: ["op", "read", "{ref}"]
      auth:
        service_account_token:            # optional; omit to use the desktop op session
          file: ~/.config/anyctl/sa-token # exactly one of file | value | env

    # Generic exec — any {ref}-templated command's stdout (pass, vault, sops, …).
    pass:
      type: exec
      command: ["pass", "show", "{ref}"]  # a pass://vault/item ref → its stdout

    # File — read a value from an owner-only file (0600/0400).
    file:
      type: file                          # a file:///run/secrets/token ref
```

A provider's `type:` is `onepassword`, `exec` or `file`; omit it and it's
inferred from the scheme (`op` → onepassword, `file` → file, anything else →
exec). The scheme defaults to the provider's name (`pass:` serves `pass://`);
set `scheme:` to override it. Config load rejects an unknown type, an `exec`
provider without a `command`, a `file` provider on scheme `op`, two providers
on one scheme, and a `service_account_token` on anything but onepassword.

An op `service_account_token.file` and every `file://` path must be owner-only
(`0600`/`0400`) or they're refused. If a provider's binary isn't on `PATH`, the
error names the provider and points you at the `<PREFIX>_<SECRET>` env override.
Most new backends need no Go — a config-only `exec` or `file` provider covers
them; a bespoke one is a few edits in
[`internal/secret/provider.go`](internal/secret/provider.go), no engine changes.

## How it works

- **One executor, two faces.** The CLI and the MCP server both drive the same
  engine, so behavior is identical.
- **Transports:** `http` (curl-equivalent) and `jsonrpc-ws` (WebSocket JSON-RPC,
  used by TrueNAS).
- **Auth:** `none`, `header-key`, `bearer`, `basic`, `oauth2-client-credentials`
  (with token cache), and `ws-login`.
- **Two command sources:** hand-written `commands:`, or OpenAPI inference from a
  `spec:`. A command can also declare `steps:` for composed pipelines
  (extract → feed the next request, with `when:`/`confirm:`/`on_error:`), on
  either transport.
- **Unopinionated executor.** The binary gates nothing — it does exactly what the
  manifest says — **except** what a manifest itself opts into: a step marked
  `confirm:` (aborts unless `--yes` clears it) and [`deny:` rules](#deny-rules)
  (refuse matching request paths, exit 7). Other guardrails belong in the
  consuming layer, not the tool.
- **Unix-native.** Secrets never touch argv; manifests are re-read per call.

## Observability

Tracing is **off by default** and costs nothing unless the standard `OTEL_*` env
configures an OTLP endpoint. When set, each invocation emits one span
(`<service> <command>`) so parallel-agent calls are traceable in Tempo/Jaeger:

```sh
export OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector:4318
anyctl svc radarr list
```

Export is fail-open and flush is time-bounded — a slow or down collector never
hangs a command. Prefer an HTTPS/TLS collector; plain `http://` sends spans in
cleartext.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for build/test/lint commands, the
manifest-authoring loop, and the release process.

## License

MIT. Studies patterns from [`rest-sh/restish`](https://github.com/rest-sh/restish)
(MIT) — see [NOTICE](NOTICE).
