# assure Helm chart

OSS deployment chart for the Plate Assure service. Created for Plan 03 Phase 2c
— it bundles a PostgreSQL dependency so the open-source build runs end-to-end
without a Supabase account.

## What it deploys

- The `assure-api` container (local browser driver, no AI keys required)
- A PostgreSQL instance via the Bitnami `postgresql` subchart (toggle with
  `postgresql.enabled`)
- A `Secret` holding `POSTGRES_DSN`, wired into the container

On boot the assure binary applies its embedded migrations against
`POSTGRES_DSN`, then serves from plain Postgres.

## Quick start

```bash
helm dependency build deploy/helm/assure
helm install assure deploy/helm/assure
```

## Production

Disable the bundled database and point at a managed Postgres:

```yaml
postgresql:
  enabled: false
database:
  externalDSN: "postgres://user:pass@db.example.com:5432/assure?sslmode=require"
  # — or — source it from a secret you manage:
  # existingSecret: assure-db
  # secretKey: POSTGRES_DSN
```

Supply auth / AI / Browserbase configuration via `config.extraEnv` referencing
your own secrets — none of it is required for the OSS local-browser path.
