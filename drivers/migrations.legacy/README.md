# Legacy migrations — DO NOT EDIT

These hand-written SQL files were the original migration scheme. As of 2026-05-19
they are **no longer the source of truth**: the live Supabase schema drifted from
this file (live had `app_id` and `config` columns it never declared, and was
missing the `repository_url` column it did declare). That drift caused a 500 on
`POST /api/v1/import/github` when the handler tried to write `repository_url`.

The migration workflow now lives in [`../../supabase/migrations/`](../../supabase/)
and is managed by the [Supabase CLI](https://supabase.com/docs/guides/cli). The
first file there is a baseline `db pull` capturing the live schema as it actually
exists; every change after that is a new timestamped migration applied with
`supabase db push`.

This directory is kept only for historical reference (so `git blame` on the old
schema still resolves). **Do not add new files here.**

See `../../supabase/README.md` for the new workflow.
