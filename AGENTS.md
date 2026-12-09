# Laravel for Go Application

This is a full-stack Laravel for Go application with an Inertia + React + TypeScript + Tailwind frontend.

## Mandatory approval and scope policy

- Act only within the scope explicitly authorized by the user. Approval of a goal does not authorize all methods for achieving it.
- Before invoking any tool or command that could change a database, download external files, install dependencies, or otherwise act outside the approved scope, state the proposed action, its target, and its expected effects. Wait for explicit user approval before proceeding. Tool availability or sandbox permissions alone are not user approval.
- Apply the same rules to scripts, automated tests, background jobs, and delegated agents. If approval is missing or denied, do not proceed or use another method to produce the same effect.

## Mandatory Superpowers workflow

- Always use the applicable Superpowers skills for project work. For feature changes, get design and plan approval before implementation; use test-driven development, independent review, and verification before reporting completion.
- Use the subagent-driven workflow for implementation. Prefer `ponta/code` with `medium` reasoning; use `high` for difficult tasks and fall back to `medium` if unsupported.
- Keep Superpowers design and plan documents local under the ignored `docs/` directory; do not force-add them. The approval, scope, and database policies still apply to every workflow step and every subagent.

## Test-server deployment

- The user grants standing approval to deploy verified feature updates to the existing pDrive test server on `0.0.0.0:8000` after implementation, tests, and independent review. Deploy automatically and verify the running release before reporting completion. Frontend-only updates should not restart the backend or worker.
- This approval is for the existing test server only. It does not authorize database writes or migrations, live S3 mutations, dependency installation/downloads, or production deployment.

## Mandatory database policy

- Never create, provision, start, or use a separate database, instance, or cluster for this project, including temporary, disposable, isolated, embedded, containerized, or test databases. Do not run automatic test setup that creates or clones a database (including via Laravel's database refresh helpers).
- Use only pDrive's existing configured database. Obtain explicit approval before applying migrations or running any test or command that writes to it. Once approved, verify the command targets the existing database and will not create another one.
- If a check cannot run within these constraints, skip it and report why. Do not work around the policy by using a different database.

## Project Layout

- `bootstrap/app.go` — Application options (`bootstrap.Options()`), routes, middleware, database drivers, migrations, seeders, commands, schedule, listeners, jobs, and services.
- `routes/` — Route definitions (`web.go`, `api.go`, `channels.go`).
- `handlers/` — Request handler packages organized by resource.
- `models/` — Database models (and `CurrentUser`).
- `services/` — Application services built in `services.New` and accessed via `services.From(ctx)`.
- `commands/` — Console commands and scheduled tasks.
- `jobs/` — Queued jobs.
- `events/` & `listeners/` — Application events and listeners.
- `database/` — Migrations, seeders, and factories.
- `resources/js/pages/` — Inertia React page components.
- `tests/feature/` — Feature and direct component tests using `tests.New(t)`.

## Commands

- Run tests: `go test ./...` (filter by name, e.g. `go test ./tests/feature -run Posts`)
- Run app commands: `laravel <command>` (e.g. `laravel route:list`, `laravel list`, `laravel migrate`), or `go run . <command>` if the `laravel` CLI is not installed
- Vet Go: `go vet ./...`
- Format Go: `gofmt -w .`
- Typecheck frontend: `npm run types:check`
- Lint/format frontend: `npm run check` / `npm run check:fix`
- Build frontend assets: `npm run build` (or `npm run build:ssr` for SSR)

## Conventions

- Check the installed framework docs first. Never guess Laravel for Go APIs from Laravel PHP or other Go frameworks—use the `writing-laravel-go-apps` skill to locate and read the exact Markdown docs for the installed `go.laravel.com` version.
- Check sibling files before adding new code and match the application's existing patterns. Be disciplined about creating new folders—organize cleanly by domain, keep a model's authorization policy alongside the model (or in `policies/` if the project uses one), and group small sets of events or listeners together rather than splitting every type into its own file.
- Keep handlers lean and resource-oriented, using standard CRUD actions (`Index`, `Show`, `Create`, `Store`, `Edit`, `Update`, `Destroy`). When an operation doesn't fit those verbs, create a focused sub-resource handler package rather than adding custom verb functions to an existing resource.
- Write expressive, direct, idiomatic Go. Favor clear domain names, short cohesive functions, and shallow structure over layers of indirection (no speculative repositories or abstract wrappers). Use comments sparingly—only for a non-obvious *why*, never to narrate what the code does.
- Keep tests straightforward and focused on app behavior. Write HTTP feature tests (`client.Get`, `client.Post`, etc.) with subsystem fakes (`queuetest.New`, `mailtest.New`, etc.), and test jobs, listeners, and scheduled logic directly in their own test files. Verify changes with real tests rather than throwaway scripts, and do not test framework behavior itself.

## Frontend UI conventions

- Use HeroUI components for UI primitives and Tailwind CSS v4 utilities for layout, spacing, responsive behavior, and state styling. Prefer HeroUI props, variants, and slots over custom component CSS.
- Keep shared design tokens (colors, typography, spacing, radii, and shadows) in the main Tailwind CSS entry point using `@theme` and HeroUI theme variables. Support light and dark themes through shared tokens rather than duplicating component styles.
- Avoid page-specific stylesheets and custom selectors by default. Add custom CSS only when a design cannot reasonably be expressed using HeroUI and Tailwind utilities, and keep the exception small.

## Skills

Load the relevant skill under `.agents/skills/` when working on these areas:

- `writing-laravel-go-apps` — Locating version-matched framework docs, application structure, resource handlers, action functions, and Go style.
- `database-and-models` — Models, queries, relationships, forward-only migrations, schema builder, and factories.
- `validation-and-input` — Typed request bodies (`r.Validate`), query structs (`r.Query`), `validation.For` rules, and custom rules.
- `auth-and-authorization` — Session/request authentication, `models.CurrentUser`, `auth.Ability` policies, and permission checks.
- `queues-and-workflows` — Queued jobs, durable workflows, events, listeners, and scheduled tasks.
- `testing-laravel-go-apps` — Writing feature tests, database/factory/seeder setup, faking subsystems, and testing jobs and scheduled code directly.
- `inertia-frontend` — Building Inertia v3 + React + TypeScript pages, forms, shared props, and Vite Plus assets.
