<p align="center"><a href="https://laravel.com" target="_blank"><img src="https://raw.githubusercontent.com/laravel/art/master/logo-lockup/5%20SVG/2%20CMYK/1%20Full%20Color/laravel-logolockup-cmyk-red.svg" width="400" alt="Laravel Logo"></a></p>

# pDrive

pDrive uses the official [Laravel for Go](https://laravel.com/go/docs/installation) starter with Inertia, React, TypeScript, Tailwind CSS, and Vite Plus.

## Local development

Install Go 1.27 or later, a Node.js version supported by the project (22.18+, 24.11+, or 26+ within the ranges declared in `package.json`), PostgreSQL, and the [Laravel CLI](https://laravel.com/go/docs/installation#installing-the-laravel-cli).

If you do not already have a local environment file, run `cp .env.example .env` and then `laravel key:generate`. Set `DATABASE_URL` in `.env` to your PostgreSQL connection, then run:

```sh
npm ci
laravel migrate
laravel dev
```

Open <http://127.0.0.1:8000>. Run `go test ./...` and `npm run types:check` to check the starter.

### Opt-in Vite preview proxy

Normal frontend development is unchanged: Vite listens on `localhost` and uses its built-in defaults. To exercise the preview proxy setup, set the flag in the shell when starting the dev processes:

```sh
PDRIVE_VITE_PROXY=1 npm run dev
```

If the backend is already running, use `PDRIVE_VITE_PROXY=1 npm run dev:vite` instead. With the flag set, Vite:

- listens on `0.0.0.0:5173` and fails if that port is taken;
- sets `allowedHosts` to `preview-5173.ponta.dev` and serves generated URLs from `https://preview-5173.ponta.dev`;
- allows CORS only from `https://preview-8000.ponta.dev`;
- uses `wss://preview-5173.ponta.dev:443` for HMR, with `clientPort: 443`;
- keeps the existing `storage/` watcher ignore.

The TLS proxy for `preview-5173.ponta.dev` must forward HTTP and WebSocket upgrades to Vite on port 5173 while preserving the `preview-5173.ponta.dev` Host header; the app itself remains on `preview-8000.ponta.dev`. The flag is read from the process environment during Vite config resolution, so putting it only in `.env` is not enough. Leave it unset for ordinary local development.

`laravel-vite-plugin` writes `public/hot` while Vite runs. With this flag, the marker contains `https://preview-5173.ponta.dev` because `server.origin` is set. While the marker exists, Laravel serves assets from the dev server, so checks or tests that expect built assets in `public/build` can be affected. Stop Vite normally to remove `public/hot`; the marker is gitignored.

## Single-owner authentication

pDrive does not support signup or passwords. After reviewing any existing users in a database carried over from the starter, migrate and provision the owner once:

```sh
laravel migrate
laravel owner:create --name 'Owner' --email 'owner@example.com'
```

With no Laravel CLI, use `go run . migrate` and `go run . owner:create ...`. An existing sole user is retained as the owner; the migration fails rather than deleting data if more than one user exists.

- **Email OTP:** set a real mailer (e.g. `MAIL_MAILER=resend`, `RESEND_API_KEY` and a verified `MAIL_FROM_ADDRESS`). The log mailer is deliberately blocked for OTP outside tests. Codes last five minutes, are tied to the browser session, and are single-use with up to five attempts and one send per minute for the owner.
- **Authenticator:** enroll after signing in, then confirm the displayed secret with a TOTP code. Once active, TOTP is required after email OTP or Google, never accepted on its own. Before enabling TOTP, retain access to the authenticator or register a passkey on a backup device; recovery and factor removal are not exposed by this version.
- **Google:** set `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET` and `GOOGLE_REDIRECT_URL`. Register the full HTTPS `/auth/google/callback` URL in Google Cloud. pDrive signs in the existing owner when Google's verified Gmail or Google Workspace email matches the owner. No manual linking or account creation. Use email OTP for addresses Google does not manage.
- **Passkey:** set `PASSKEY_RP_ID` to the RP domain and `PASSKEY_ORIGINS` to the comma-separated allowed browser origin(s), e.g. `https://drive.example.com`. Use HTTPS outside loopback development. An enrolled passkey with user verification can sign in on its own.

Use HTTPS and secure session cookies in deployment, a server-side session driver (e.g. `database`), and a shared cache store for rate limiting. Preserve the app encryption key when deploying; it also protects the enrolled TOTP secret. By default Laravel creates numbered databases for development tests. If `DATABASE_URL` already points to a dedicated test database, run `PDRIVE_USE_CONFIGURED_TEST_DB=1 go test ./...` to use it directly. This applies pending migrations to that database and rolls back each test’s data changes. Do not use this flag against a production database or a database containing an existing owner.

### SMTP for email OTP

To use Gmail as the sender, configure these variables in your local environment file:

```dotenv
MAIL_MAILER=smtp
MAIL_HOST=smtp.gmail.com
MAIL_PORT=587
MAIL_ENCRYPTION=starttls
MAIL_USERNAME=your-sender@gmail.com
MAIL_PASSWORD="your-app-password"
MAIL_FROM_ADDRESS=your-sender@gmail.com
MAIL_FROM_NAME=pDrive
```

Use a Google App Password (requires 2-Step Verification and an eligible account), not your normal Google password. The sender can differ from the owner's login email. For implicit TLS, set `MAIL_PORT=465` and `MAIL_ENCRYPTION=tls`. The transport verifies the SMTP server certificate and never falls back to plaintext. It uses SMTP AUTH PLAIN over TLS when credentials are supplied; omit both credentials only for an authorized relay. Restart pDrive after changing its environment.

Run `./app mail:check` after building the Go binary to check SMTP connectivity, TLS, authentication and the configured envelope sender. It does not send a message or verify inbox delivery. Failed attempts report the SMTP stage and numeric reply code when available, without logging the reply text or OTP.

### Auth JSON endpoints

The routes use session cookies and Laravel's web CSRF middleware. First call `GET /auth/session`, keep the cookies, and echo the current `XSRF-TOKEN` cookie in `X-XSRF-TOKEN` on mutations. Send `Accept: application/json`. For security setup, sign in within the last ten minutes.

| Method and path | Purpose |
| --- | --- |
| `GET /auth/session` | Get current owner or `null` and enabled provider configuration. |
| `POST /auth/email/request` | Send `{"email":"…"}`; valid requests get a generic `202`. |
| `POST /auth/email/verify` | Submit `{"code":"123456"}`. |
| `POST /auth/totp/verify` | Submit `{"code":"123456"}` after a `202 totp_required` response. |
| `POST /auth/google/start` | Returns `url` for browser navigation; Google returns to the login callback. |
| `POST /auth/passkey/start`, `POST /auth/passkey/finish` | Get WebAuthn `publicKey` options; submit the serialized browser assertion as JSON. |
| `POST /auth/settings/totp/start`, `POST /auth/settings/totp/confirm` | Get `secret` and `uri`; confirm with `{"code":"123456"}`. |
| `POST /auth/settings/passkey/start`, `POST /auth/settings/passkey/finish?label=…` | Get registration options; submit the serialized browser credential as JSON. |
| `DELETE /auth/session` | Log out. |

## Cloud file API

These owner-only endpoints use the same session and CSRF protections as the auth API. IDs are pDrive database IDs, not provider references. List endpoints return up to 100 rows; repeat the request with `after=next_after` to continue.

| Method and path | Input or behavior |
| --- | --- |
| `GET /clouds` | List connection summaries without credentials. |
| `POST /clouds/s3` | Check the bucket and save the connection only on success. Accepts `display_name`, `bucket`, `region`, `endpoint`, `addressing_style`, `access_key_id`, `secret_access_key`, optional `session_token`, and optional `skip_tls_verify` for compatible endpoints. |
| `POST /clouds/{connection}/browse` | Refresh and return one S3 folder page; JSON `parent_id` (null for root) and optional opaque `after` from the previous `next_after`. |
| `GET /clouds/{connection}/items` | List indexed children; optional `parent` is an indexed folder ID, omitted for root. |
| `GET /clouds/{connection}/items/{item}/download` | Stream as an attachment. |
| `GET /clouds/{connection}/items/{item}/preview` | Stream a detected raster image or plain text. Other formats return 501. |
| `POST /clouds/{connection}/items/upload` | Multipart `file` (up to 16 MiB, subject to request limits), optional `name` and `parent_id`. |
| `POST /clouds/{connection}/items/folders` | JSON `{"name":"Reports","parent_id":null}`. |
| `PATCH /clouds/{connection}/items/{item}/name` | JSON `{"name":"Report.pdf"}`. |
| `PATCH /clouds/{connection}/items/{item}/parent` | JSON `{"parent_id":123}`, or `null` for root. The destination must be in the same connection. |

To connect Amazon S3, leave `endpoint` blank; pDrive uses the AWS regional endpoint. For an S3-compatible provider, supply the public HTTPS API origin (not a bucket URL, CDN URL, or admin console URL) and the provider’s signing region, such as `auto` where documented. Choose `path` (`endpoint/bucket/key`) or `virtual` (`bucket.endpoint/key`) based on provider requirements. Supply a session token only for temporary credentials. A public HTTPS endpoint can use any valid TCP port. TLS certificate verification is on by default; disable it only for a trusted compatible endpoint when a valid certificate cannot be used. This does not allow private destinations. The connection check uses `ListObjectsV2` and requires bucket list access; it does not write to the bucket. File operations need the corresponding object permissions. The app stores access keys and session tokens encrypted using a key derived from `APP_KEY`. Keep `APP_KEY` stable; cloud credentials do not currently use `APP_PREVIOUS_KEYS`.

Browsing S3 lists one live page and indexes those results; it does not reconcile unseen items, start a full scan, or calculate account usage. The S3 connection also supports preview, download, upload and folder creation through the file API. S3/MinIO files support rename, move within the same connection, Trash, restore, and permanent deletion. Rename, move, Trash and restore use a conditional write with a 16 MiB per-file limit. Move destinations are drawn from folders already indexed by browsing. On a versioned bucket, rename, move and soft delete affect the current object without wiping older source versions. Permanent deletion verifies versioning and deletes every version and delete marker of the exact key, never other prefix matches. Provider permissions, versioning limits and Object Lock can prevent completion. OAuth connection setup and token refresh are not available yet.

S3/MinIO folder operations use a durable per-connection job and show progress. They require the folder operations migration and a separately started `app cloud:work-folders --confirm` worker. Moves and Trash transfers preserve the tree, refuse an occupied destination prefix, and verify every copy before beginning conditional source removal. They accept at most 10,000 live objects per tree, up to 16 MiB each. Permanent deletion also verifies deletion of all versions and markers below the exact folder prefix, with a 10,000 version/marker cap and no per-file size limit. Job interruption or an unverified result can leave copies behind and is reported as partial; review both prefixes before trying again. Providers must honor conditional writes and deletes. A worker may hold the connection mutation lock while a job runs; browsing and other mutations on that connection can wait or time out.

Trash can be restored for 7 days. Expired objects can be removed with `app cloud:purge-trash --connection=ID --confirm`; it is not scheduled automatically. Noncurrent versions of previously restored Trash objects can be retained by versioned buckets; configure a lifecycle rule for the reserved `.pdrive-trash/` prefix if you need to expire those versions too.

A provider mutation and the PostgreSQL index update are not atomic across systems. If the provider succeeds but the index update fails, reconcile before retrying an upload or folder creation; repeating those operations can create duplicates on providers that allow them.

## About Laravel

Laravel for Go is a full-stack web framework built for ambitious applications. We believe building software should be a productive, rewarding experience from day one. Laravel gives you everything you need out of the box by handling the foundational pieces of modern web development, such as:

- [Simple, fast routing engine](https://laravel.com/go/docs/routing).
- Expressive [request validation](https://laravel.com/go/docs/validation).
- Multiple back-ends for [session](https://laravel.com/go/docs/session) and [cache](https://laravel.com/go/docs/cache) storage.
- Expressive, intuitive [database ORM](https://laravel.com/go/docs/models).
- Database agnostic [schema migrations](https://laravel.com/go/docs/migrations).
- [Robust background job processing](https://laravel.com/go/docs/queues).
- [Concurrent task management](https://laravel.com/go/docs/tasks).
- [Durable, fault-tolerant workflows](https://laravel.com/go/docs/workflows).
- [Real-time event broadcasting](https://laravel.com/go/docs/broadcasting).
- Modern full-stack frontend integration with [Inertia](https://laravel.com/go/docs/inertia).

Laravel is accessible, powerful, and provides tools required for large, robust applications.

## Learning Laravel

Laravel for Go has extensive and thorough [documentation](https://laravel.com/go/docs), making it a breeze to get started with the framework. If you're new to Laravel for Go, start with the [installation guide](https://laravel.com/go/docs/installation).

## Code of Conduct

In order to ensure that the Laravel community is welcoming to all, please review and abide by the [Code of Conduct](https://laravel.com/docs/contributions#code-of-conduct).

## Security Vulnerabilities

If you discover a security vulnerability within Laravel, please send an e-mail to Taylor Otwell via [taylor@laravel.com](mailto:taylor@laravel.com). All security vulnerabilities will be promptly addressed.

## License

Laravel for Go is open-sourced software licensed under the [MIT license](https://opensource.org/licenses/MIT).
