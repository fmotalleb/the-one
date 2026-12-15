# the-one

Run multiple services under a single Linux container entrypoint. The supervisor
runs as PID 1, reaps adopted children and starts services as their dependencies
become ready. If an instance exhausts its retries, the supervisor stops the
container with exit code 1.

## Try the example

The [example image](examples/Dockerfile) copies the static binary into Nginx.
A one-shot service creates the readiness file before the server starts.

```sh
arch=$(go env GOARCH)
CGO_ENABLED=0 GOOS=linux go build -o "dist/linux/$arch/the-one" .
docker build -t the-one:local -f Dockerfile dist
docker build -t the-one-example --build-arg INIT_IMAGE=the-one:local examples
docker run --rm -d --name one-example -p 127.0.0.1:8080:80 the-one-example
docker exec one-example /the-one status -c /config.yaml
curl http://127.0.0.1:8080/ready
docker stop one-example
```

Use the [example configuration](examples/config.yaml) as a starting point.
The release image at `ghcr.io/fmotalleb/the-one` contains the binary at
`/the-one`. Supply the services, configuration and any CA certificates for
HTTPS or SMTP in your application image. Set `STOPSIGNAL SIGTERM` and use
the exec form of `ENTRYPOINT` so the supervisor receives container signals.

## Commands

```sh
the-one validate -c ./config.yaml
the-one -c ./config.yaml
the-one status -c ./config.yaml
```

`-c` or `--config` defaults to `./config.yaml`. Use `-v` or `--verbose` for
debug text logs. The default supervisor logs are JSON on stderr. Use
`--version` to print the build version.

`validate` checks the graph, templates and environment inputs in memory.
`status` reads live state from the API and lists services as `unknown` if the
API is disabled or unavailable.

## Configuration

Use a single YAML document with `version: 1`. Define services by name. The
loader rejects unknown settings, duplicate names, unavailable dependencies
and cycles. A root file can include local globs and HTTP(S) documents.
Include paths resolve relative to the declaring file or URL. Each document
loads once. Only the root sets `api` and `shutdown_timeout`.

```yaml
version: 1
include: ["services/*.yaml"]
shutdown_timeout: 30s
api:
  enabled: true
  listen: 127.0.0.1:9700
templates:
  - source: /app/templates
    destination: /run/app
    extension: .template
    chmod: 0o600
    dir_chmod: 0o750
    overwrite: true
    fatal: true
contacts:
  ops:
    webhook: '{{ env "ALERT_URL" }}'
services:
  migrate:
    type: one-shot
    command: [/app/migrate]
    timeout: 2m
  worker:
    requires: [migrate]
    instances: 2
    command: [/app/worker, --foreground]
    working_dir: /app
    inherit_env: false
    env_files: [/run/app/worker.env]
    env: {MODE: production}
    stdout: stdout
    stderr: stderr
    restart: {count: 5, delay: 1s, max_delay: 16s}
    health_check:
      type: cmd
      command: [/app/check-worker]
      ok_exit_codes: [0]
      output_matcher: ready
      attempts: 10
      interval: 1s
      timeout: 15s
    notify: [ops]
```

Commands run as argument arrays. To use shell expansion, specify the shell
explicitly, for example `[/bin/sh, -c, "echo hello"]`. Use foreground
processes. A bare executable name resolves through the supervisor's `PATH`.
Instances inherit the supervisor's working directory by default. Relative
environment files and output paths resolve from the service working directory.
Environment precedence runs from optional parent variables through ordered
`KEY=value` files to explicit `env` values. Output streams default to their
matching container streams and also accept `stdout`, `stderr` or append-only
file paths.

### Startup and recovery

- `enabled` defaults to true. A `lazy: true` service runs only when an active
  service requires it directly or transitively.
- `normal` is the default. One running instance with a successful startup
  check makes the service ready. Without a probe, startup establishes readiness.
  Each instance restarts independently, including after a clean exit.
- `one-shot` (alias `single-shot`) completes after all instances exit 0.
  Only failed instances retry. The optional `timeout` limits each shot attempt.
- `multi-shot` runs initially like a one-shot and runs again when a direct
  dependency completes another shot or regains readiness. Overlapping triggers
  queue one additional run. All direct requirements must be ready for a run.
- Startup probes support HTTP GET with a 2xx response, TCP connect and
  command execution. Use `address` for HTTP and TCP. A command accepts exit
  code 0 by default. An optional regular expression checks the first 64 KiB
  of HTTP body or command stdout. Defaults are 30 attempts, a 1s interval
  and a 30s overall timeout. Exhausting a probe fails the current run.
- `restart.count` counts additional tries. Zero stops at the first failure.
  The default is unlimited for normal services and three retries per shot.
  Fibonacci delays start at 1s and cap at 16s. A clean normal exit resets
  the failure count and waits the initial delay before restarting.
- `SIGTERM` and `SIGINT` initiate shutdown in reverse dependency order.
  A second signal or the shared deadline forces remaining process groups
  to exit. An operator stop returns 0. The default grace period is 30s.
  Configure the container runtime to allow enough time for that period.
  A graph of successful shots stays available until shutdown.

### Templates and observability

Configuration strings and template files support Go template expressions,
including `env`, `b64enc`, `b64dec`, `toJSON`, `fromJSON`, `toUpper`, `toLower`,
`trim`, `join` and `replace`. Template directories preserve subdirectories and
strip the matching suffix. Defaults are `.template`, file mode `0o644`, directory
mode `0o755` and enabled, overwrite and fatal all true. Use `fatal: false`
to log a rendering warning and continue.

The optional API serves `GET /services` and `GET /metrics` on
`127.0.0.1:9700` by default when enabled. The status response contains a
`services` map with per-instance PIDs, states and retries, plus `count`.
Prometheus exposes `the_one_service_state`, `the_one_service_count` and
`the_one_engine_info`.

On terminal failure, `notify` selects named contacts. Webhooks receive
JSON fields `subject`, `message` and `time` by POST with optional `method`
and `headers` overrides. Telegram uses a `telegram` bot token and a list of
numeric `chat_ids`. SMTP uses `smtp` (host and port), `from`, `to` (a list)
and optional `username` and `password`. Delivery runs during shutdown for
up to five seconds within the shared deadline.

## Development

Use Go 1.26.12 or later on Linux. Run `go test -race ./...` for package tests and
`make integration` for the Docker PID 1 tests. Run
`go tool goreleaser release --clean --snapshot` to build local Linux amd64
and arm64 release artifacts.
