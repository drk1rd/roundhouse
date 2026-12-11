# Deployment

Roundhouse is one static binary. It needs Postgres for usage history and
for keys created at runtime. Without a database it still routes and fails
over, but records go only to the log and to metrics.

## Docker Compose

The bundled Compose file runs Roundhouse with Postgres:

```bash
git clone https://github.com/drk1rd/roundhouse && cd roundhouse
cp roundhouse.example.yaml deploy/roundhouse.yaml   # edit providers and models
cp deploy/.env.example deploy/.env                   # fill in keys and passwords
docker compose -f deploy/docker-compose.yml up -d
curl localhost:8080/readyz
```

Open `http://localhost:8080` and sign in with `ROUNDHOUSE_ADMIN_TOKEN`.
With `ROUNDHOUSE_SECRET_KEY` set, add providers, models and applications
from the console; the config file can then stay minimal.

The Roundhouse container runs read-only, as a non-root user, with all
capabilities dropped. Two volumes hold data worth keeping: `pgdata` (usage
history) and `rhdata` (usage records waiting for Postgres, if it was ever
unreachable).

## Docker

```bash
docker run -d --name roundhouse -p 8080:8080 \
  -v $PWD/roundhouse.yaml:/etc/roundhouse/roundhouse.yaml:ro \
  -v roundhouse-data:/var/lib/roundhouse \
  -e DATABASE_URL=postgres://... -e OPENROUTER_API_KEY=... \
  ghcr.io/drk1rd/roundhouse:latest
```

Images are built for `linux/amd64` and `linux/arm64` on a distroless base,
with SBOM and provenance attestations. Release images are signed with
cosign:

```bash
cosign verify ghcr.io/drk1rd/roundhouse:v0.2.1 \
  --certificate-identity-regexp 'https://github.com/drk1rd/roundhouse/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Binary

Download a release from GitHub, or build from source:

```bash
go install github.com/drk1rd/roundhouse/cmd/roundhouse@latest
roundhouse check -config roundhouse.yaml
roundhouse serve -config roundhouse.yaml
```

A source build without the console assets serves the API only. To include
the console, build `web/` first (`npm ci && npm run build`) and then the
binary.

## Commands

| Command | |
|---|---|
| `roundhouse serve` | Run the gateway (the default). |
| `roundhouse check` | Validate the config and the environment it references. |
| `roundhouse keygen -name <app>` | Create a virtual key and print it with its SHA-256 for the config. |
| `roundhouse healthcheck` | Exit 0 if the local instance is ready. Used by the image's `HEALTHCHECK`. |
| `roundhouse version` | Print the version and commit. |

Environment: `ROUNDHOUSE_CONFIG` (config path) and `ROUNDHOUSE_DATA_DIR`
(spill files; `/var/lib/roundhouse` in the image).

## Behind a reverse proxy

Roundhouse serves plain HTTP. Put TLS in front of it with your load
balancer, Caddy, nginx or Traefik. For streaming, turn off response
buffering and allow long reads:

```nginx
location / {
    proxy_pass http://roundhouse:8080;
    proxy_http_version 1.1;
    proxy_buffering off;
    proxy_read_timeout 600s;
}
```

## Several instances

One instance handles a lot of traffic. To run several, for redundancy or
behind a load balancer, point them all at the same Postgres and set
`redis.url`. Then:

- Rate limits are counted in Redis, atomically, on Redis's clock.
- Budgets are synced through Redis every second.
- The response cache lives in Redis.
- Key changes made on one instance reach the others at once.

Provider key cooldowns and circuit breakers stay per instance, so each
instance learns about a bad key or model on its own. If Redis becomes
unreachable, requests keep flowing: limits let them through, the cache
misses, and each instance falls back to its own budget counts.

## Kubernetes

A Helm chart is published with each release:

```bash
kubectl create secret generic roundhouse \
  --from-literal=ROUNDHOUSE_ADMIN_TOKEN=$(openssl rand -hex 32) \
  --from-literal=ROUNDHOUSE_SECRET_KEY=$(openssl rand -hex 32) \
  --from-literal=DATABASE_URL=postgres://roundhouse:...@postgres:5432/roundhouse \
  --from-literal=REDIS_URL=redis://redis:6379/0
helm install roundhouse oci://ghcr.io/drk1rd/charts/roundhouse --version 0.2.1 \
  --set existingSecret=roundhouse
```

The chart is in [`deploy/helm/roundhouse`](../deploy/helm/roundhouse); its
`values.yaml` explains every option. It runs two replicas behind a Service
with:

- the gateway's config in a ConfigMap, built from `config:` in the values,
  with `${VAR}` references filled from the Secret (or use the
  [secret manager references](configuration.md#secret-managers));
- `/readyz` and `/healthz` probes, a `preStop` pause and a 75-second grace
  period so streams finish during rollouts, zero-downtime rolling updates and
  a PodDisruptionBudget;
- a non-root, read-only container with every capability dropped;
- optional Ingress, a Gateway API **HTTPRoute** (with a long request timeout
  for streams), a HorizontalPodAutoscaler, and a Prometheus Operator
  ServiceMonitor for `/metrics`;
- a ServiceAccount you can annotate for cloud identities: an IAM role for
  Bedrock and Secrets Manager, or a Google service account for Vertex AI and
  Secret Manager.

The chart does not run Postgres or Redis; point it at yours. With more than
one replica, set `REDIS_URL` so limits, budgets and the cache are shared.

Without Helm, the image works as a plain Deployment: mount the config at
`/etc/roundhouse/roundhouse.yaml`, use the probes above, set
`terminationGracePeriodSeconds` above `server.shutdown_timeout`, and mount
`/var/lib/roundhouse` if spilled usage records should survive a restart.

## Postgres

- Tested with Postgres 17. Migrations run at startup.
- Size: about 1 KB per request in the raw table, plus small hourly rollups.
  Set `usage.retention` to bound the raw table.
- Back it up like any other database. The raw table can be rebuilt from
  nothing, but the rollups and runtime keys cannot.

## Upgrading

Replace the binary or image and restart. Migrations are forward-only and run
at startup. Read the [changelog](../CHANGELOG.md) before upgrading across
minor versions while Roundhouse is below 1.0.
