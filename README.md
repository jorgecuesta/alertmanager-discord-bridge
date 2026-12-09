# alertmanager-discord-bridge

[![CI](https://github.com/jorgecuesta/alertmanager-discord-bridge/actions/workflows/ci.yml/badge.svg)](https://github.com/jorgecuesta/alertmanager-discord-bridge/actions/workflows/ci.yml)
[![CodeQL](https://github.com/jorgecuesta/alertmanager-discord-bridge/actions/workflows/codeql.yml/badge.svg)](https://github.com/jorgecuesta/alertmanager-discord-bridge/actions/workflows/codeql.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/jorgecuesta/alertmanager-discord-bridge/badge)](https://scorecard.dev/viewer/?uri=github.com/jorgecuesta/alertmanager-discord-bridge)
[![Go Report Card](https://goreportcard.com/badge/github.com/jorgecuesta/alertmanager-discord-bridge)](https://goreportcard.com/report/github.com/jorgecuesta/alertmanager-discord-bridge)
[![License](https://img.shields.io/github/license/jorgecuesta/alertmanager-discord-bridge)](LICENSE)

A small HTTP service that receives [Prometheus Alertmanager](https://prometheus.io/docs/alerting/latest/alertmanager/)
webhooks and posts them to Discord as readable embeds: **one embed per alert**,
with a single, unambiguous level, the affected object in the title and where it
lives.

- Standard library only, a single static binary, distroless nonroot image.
- Multiple Discord channels from one deployment (`POST /alert/<channel>`).
- Optional bearer-token auth, role/user/`@here` mentions only for DOWN alerts.
- Respects Discord limits (field sizes, 10 embeds and 6000 characters per
  message) and rate limits.
- Prometheus metrics, JSON logs, health probes.

## Why not the native Discord integration?

Alertmanager ships a [`discord_configs`](https://prometheus.io/docs/alerting/latest/configuration/#discord_config)
receiver. It posts one message per alert *group*, coloured only red (firing) or
green (resolved), with a title built from the group labels. It does not tell a
broken workload from a warning, and it does not show which object or where.

| | native `discord_configs` | this bridge |
|---|---|---|
| Levels | firing / resolved | DOWN / WARNING / RECOVERED |
| Granularity | one message per group | one embed per alert |
| Object in title | no | `deployment/x`, `pod/x (container)`, `node/x`, ... |
| Where (namespace, node, ...) | no | configurable inline fields |
| Runbook link, duration | template work | built in |
| Mentions | in the template, always | only when something is DOWN |

## What it looks like

Three levels, never contradictory. Text mocks of each embed:

**DOWN** (red): firing, and `severity="critical"` or the alert is in the
[broken set](#levels-and-the-broken-set).

```text
| 🔴 DOWN · pod/api-7f9 (app) · ml-demo
| **Trigger:** `KubePodCrashLooping`
|
| What        Pod is crash looping.
| Namespace   `ml-demo`      Node  `worker-1`      Since  2026-11-30 12:00 UTC (5m)
| Detail      Pod ml-demo/api-7f9 (app) is in waiting state (reason: CrashLoopBackOff).
| How to fix  Guide: what KubePodCrashLooping means and how to fix it   (link)
```

**WARNING** (yellow): any other firing alert.

```text
| 🟡 WARNING · pvc/data-db-0 · databases
| **Trigger:** `KubePersistentVolumeFillingUp`
|
| What        PersistentVolume is filling up.
| Namespace   `databases`    Since  2026-11-30 09:12 UTC (3h 4m)
| Detail      The PersistentVolume claimed by data-db-0 is only 12.4% free.
| How to fix  Guide: what KubePersistentVolumeFillingUp means and how to fix it   (link)
```

**RECOVERED** (green): the alert resolved.

```text
| 🟢 RECOVERED · deployment/api · ml-demo
| **Trigger:** `KubeDeploymentReplicasMismatch`
|
| What happened  Deployment has not matched the expected number of replicas.
| Namespace      `ml-demo`   Lasted  42m (until 14:30 UTC)
```

The rule's own `severity` label is deliberately not shown: the level already
says how bad it is.

## Quick start

### Docker

```sh
docker run --rm -p 8080:8080 \
  -e DISCORD_WEBHOOK_URL='https://discord.com/api/webhooks/<id>/<token>' \
  ghcr.io/jorgecuesta/alertmanager-discord-bridge:latest
```

### Kubernetes

Example manifests, one resource per file, are in
[`deploy/kubernetes/`](deploy/kubernetes/): a `Deployment` (non-root,
read-only root filesystem, all capabilities dropped, `RuntimeDefault` seccomp,
liveness and readiness probes), a `Service`, and an example `Secret`.

```sh
kubectl create namespace monitoring
kubectl -n monitoring create secret generic alertmanager-discord-bridge \
  --from-literal=webhook-url='https://discord.com/api/webhooks/<id>/<token>' \
  --from-literal=auth-token="$(openssl rand -hex 32)"
kubectl apply -f deploy/kubernetes/deployment.yaml -f deploy/kubernetes/service.yaml
```

### Alertmanager configuration

```yaml
route:
  receiver: discord
receivers:
  - name: discord
    webhook_configs:
      - url: http://alertmanager-discord-bridge:8080/alert
        send_resolved: true
        # Only when the bridge has AUTH_TOKEN / AUTH_TOKEN_FILE set:
        http_config:
          authorization:
            type: Bearer
            credentials_file: /etc/alertmanager/secrets/alertmanager-discord-bridge/auth-token
```

Use the Service's full name (`alertmanager-discord-bridge.<namespace>.svc`) when
Alertmanager runs in another namespace. Send to a named channel with
`url: http://alertmanager-discord-bridge:8080/alert/<channel>`.

With the [prometheus-operator](https://prometheus-operator.dev/), use an
`AlertmanagerConfig`:

```yaml
apiVersion: monitoring.coreos.com/v1alpha1
kind: AlertmanagerConfig
metadata:
  name: discord
  namespace: monitoring
spec:
  route:
    receiver: discord
  receivers:
    - name: discord
      webhookConfigs:
        - url: http://alertmanager-discord-bridge:8080/alert
          sendResolved: true
          httpConfig:
            authorization:
              type: Bearer
              credentials:
                name: alertmanager-discord-bridge
                key: auth-token
```

### Keep a fallback route

If the bridge is down, Alertmanager cannot deliver through it. Keep a native
`discord_configs` receiver and route to it an alert that fires when the bridge
itself is unhealthy. With Prometheus scraping the bridge's `/metrics` under
`job="alertmanager-discord-bridge"` (the scrape configuration is not part of
`deploy/`), a rule such as:

```yaml
groups:
  - name: alertmanager-discord-bridge
    rules:
      - alert: AlertmanagerDiscordBridgeDown
        # absent() also fires when the target disappeared entirely.
        expr: up{job="alertmanager-discord-bridge"} == 0 or absent(up{job="alertmanager-discord-bridge"})
        for: 5m
        labels:
          severity: critical
```

routed to the native receiver:

```yaml
route:
  receiver: discord
  routes:
    - matchers: ['alertname="AlertmanagerDiscordBridgeDown"']
      receiver: discord-native
receivers:
  - name: discord-native
    discord_configs:
      - webhook_url_file: /etc/alertmanager/secrets/discord/webhook-url
```

## Configuration

All configuration is through environment variables, validated at start-up:
an invalid value stops the process with a clear error. Webhook URLs and tokens
are never logged.

| Variable | Default | Description |
|---|---|---|
| `DISCORD_WEBHOOK_URL` | | Default channel, served at `POST /alert`. |
| `DISCORD_WEBHOOK_URL_<NAME>` | | Named channel, served at `POST /alert/<name>`, where `<name>` is `NAME` lower-cased with `_` replaced by `-` (`DISCORD_WEBHOOK_URL_ML_DEMO` serves `/alert/ml-demo`). At least one webhook is required. |
| `ALLOW_INSECURE_WEBHOOK_HOST` | `false` | Webhook URLs must be `https` on `discord.com`, `discordapp.com`, `canary.discord.com` or `ptb.discord.com` with a path under `/api/webhooks/`. `true` disables this check. For tests only. |
| `DISCORD_USERNAME` | `Alertmanager` | Name shown on messages. |
| `DISCORD_AVATAR_URL` | | Avatar shown on messages. |
| `DISCORD_MENTION` | | Text put in the message content of the default channel when the message has at least one DOWN embed, for example `@here`, `<@&ROLE_ID>` or `<@USER_ID>`. Only those mentions are allowed to ping. WARNING- and RECOVERED-only messages never mention. |
| `DISCORD_MENTION_<NAME>` | | Same, for a named channel. |
| `BROKEN_ALERTS` | see [below](#levels-and-the-broken-set) | Comma-separated alert names treated as DOWN. Replaces the default list. |
| `BROKEN_ALERTS_EXTRA` | | Comma-separated alert names appended to the list. |
| `WHERE_LABELS` | `namespace,node` | Labels shown as inline fields when present. |
| `AUTH_TOKEN` | | When set, `/alert` routes require `Authorization: Bearer <token>`. |
| `AUTH_TOKEN_FILE` | | Read the token from a file (for Kubernetes Secrets). Mutually exclusive with `AUTH_TOKEN`. |
| `LISTEN_ADDR` | `:8080` | Listen address. |
| `MAX_BODY_BYTES` | `1048576` | Maximum request body size. |
| `DISCORD_TIMEOUT` | `10s` | Timeout of one HTTP attempt against Discord. |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`. |
| `HEARTBEAT_TIMEOUT` | | Turns on the [heartbeat watch](#heartbeat-watch-dead-mans-switch): post DOWN when `POST /heartbeat` stays silent this long (at least `10s`, e.g. `5m`). |
| `HEARTBEAT_CHANNEL` | default channel | Channel name (as in `/alert/<name>`) the heartbeat messages go to. Its mention applies to the DOWN message. |
| `HEARTBEAT_NAME` | | Name shown in heartbeat messages, to tell several watchers apart. |

## Endpoints

| Method and path | Description |
|---|---|
| `POST /alert` | Alertmanager webhook, default channel. |
| `POST /alert/{channel}` | Alertmanager webhook, named channel. Unknown channel: `404`. |
| `POST /heartbeat` | Heartbeat, only when `HEARTBEAT_TIMEOUT` is set. Any authorized POST counts; the body is discarded. |
| `GET /healthz` | Liveness. |
| `GET /readyz` | Readiness. |
| `GET /metrics` | Prometheus metrics. |

`/alert` answers `204` only after every message has been posted. If Discord
fails after retries, it answers `500` so that Alertmanager retries the whole
group. When a group needed several messages and a later one failed, the retry
posts the earlier messages again, so a partial failure can duplicate them.

Discord requests are retried up to 3 attempts: on `429` after `retry_after`
(capped at 10 s), on `5xx` and network errors after 1 s, then 2 s. Other `4xx`
responses fail at once. One request spends at most 50 s posting, so it answers
before the server's 60 s write timeout.

The binary also has a `healthcheck` subcommand that calls `/healthz` on the
local listener; the image's `HEALTHCHECK` uses it, since distroless has no shell.
`-version` prints the version.

## Metrics

| Metric | Labels |
|---|---|
| `alertmanager_discord_bridge_requests_total` | `result`: `ok`, `bad_request`, `unauthorized`, `unknown_channel`, `discord_error` |
| `alertmanager_discord_bridge_alerts_total` | `level`: `down`, `warning`, `recovered` |
| `alertmanager_discord_bridge_discord_requests_total` | `code`: `2xx`, `429`, `4xx`, `5xx`, `error` (one per HTTP attempt) |
| `alertmanager_discord_bridge_heartbeats_total` | `result`: `ok`, `unauthorized`, `bad_request` |
| `alertmanager_discord_bridge_heartbeat_last_received_timestamp_seconds` | gauge, only with the heartbeat watch on; `0` before the first heartbeat |
| `alertmanager_discord_bridge_heartbeat_missing` | gauge, only with the heartbeat watch on; `1` while reported missing |
| `alertmanager_discord_bridge_build_info` | `version` (gauge, always 1) |

## Heartbeat watch (dead man's switch)

Fast alert rules do not help when Prometheus or Alertmanager itself is down:
nothing is sent, and silence looks like health. The heartbeat watch turns that
silence into a message. Alertmanager sends an always-firing alert, such as
kube-prometheus' `Watchdog`, to `POST /heartbeat` every minute. When nothing
arrives for `HEARTBEAT_TIMEOUT`, the bridge posts one DOWN message; when
heartbeats come back, it posts one RECOVERED message. The clock starts at
start-up, so a pipeline that never sent a heartbeat is reported too.

Run the watcher outside what it watches, on another node or site, and run more
than one if you can. Give each its own URL in the receiver: behind a single
load-balanced Service each watcher would only see part of the heartbeats.

```yaml
route:
  routes:
    - receiver: heartbeat
      matchers: ['alertname = "Watchdog"']
      group_wait: 0s
      group_interval: 30s
      repeat_interval: 1m
receivers:
  - name: heartbeat
    webhook_configs:
      - url: http://watcher-a:8080/heartbeat
      - url: http://watcher-b:8080/heartbeat
```

A failed Discord post is retried on the next check (every fifth of the
timeout, between 1 s and 15 s). Scrape the watchers too: if one of them dies,
your normal alerts report it, and if Alertmanager dies, the watchers do.

## Levels and the broken set

Each alert gets exactly one level:

1. **RECOVERED** if the alert is resolved.
2. **DOWN** if it is firing and has `severity="critical"`, or its `alertname`
   is in the broken set.
3. **WARNING** otherwise.

kube-prometheus labels several rules `warning` even though they mean that
something is broken right now. The default broken set lists them:

`KubePodCrashLooping`, `KubePodNotReady`, `KubeContainerWaiting`,
`KubeDeploymentReplicasMismatch`, `KubeDeploymentRolloutStuck`,
`KubeStatefulSetReplicasMismatch`, `KubeStatefulSetUpdateNotRolledOut`,
`KubeDaemonSetRolloutStuck`, `KubeDaemonSetNotScheduled`, `KubeJobFailed`,
`KubeNodeNotReady`, `KubeNodeUnreachable`, `TargetDown`,
`KubePersistentVolumeErrors`.

Replace it with `BROKEN_ALERTS` or extend it with `BROKEN_ALERTS_EXTRA`.

The title names the affected object, from the first label present:
`deployment`, `statefulset`, `daemonset`, `job_name` (`job/x`), `cronjob`,
`persistentvolumeclaim` (`pvc/x`), `pod` (`pod/x (container)`), `node`,
`instance`, then the alert name. Workload labels win over `pod` because on
workload-level kube-state-metrics alerts the `pod` label is the
kube-state-metrics pod itself.

## Verifying the image

Release images are signed keylessly with [cosign](https://github.com/sigstore/cosign)
and carry SBOM and provenance attestations:

```sh
cosign verify ghcr.io/jorgecuesta/alertmanager-discord-bridge@<digest> \
  --certificate-identity-regexp 'https://github.com/jorgecuesta/alertmanager-discord-bridge/.github/workflows/release-please.yml@refs/heads/main' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

Each GitHub release also carries `image-<version>.txt`, the image reference with
its digest, and a cosign bundle signing it. To check that a release points at
the image this repository built:

```sh
cosign verify-blob image-<version>.txt \
  --bundle image-<version>.txt.sigstore.json \
  --certificate-identity-regexp 'https://github.com/jorgecuesta/alertmanager-discord-bridge/.github/workflows/release-please.yml@refs/heads/main' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Development

```sh
make test    # go test -race with coverage
make fuzz    # 60 s of fuzzing per target
make lint    # gofmt, go vet, staticcheck, actionlint
make vuln    # govulncheck
make docker  # build the image
```

See [CONTRIBUTING.md](CONTRIBUTING.md) and [SECURITY.md](SECURITY.md).

## License

[Apache-2.0](LICENSE)
