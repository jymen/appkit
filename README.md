# appkit

Go building blocks for a server backed by PostgreSQL:
numbered SQL migrations, Postgres schemas, passwords and one-shot links,
locks shared by several processes, and a job scheduler.

```
go get github.com/jymen/appkit@latest
go mod tidy    # pulls in the packages your code imports, and pgx with them
```

Go 1.25 or later. Single dependency: [pgx v5](https://github.com/jackc/pgx).
MIT licence.

The code comes from the backend of [AbcMusicStudio](https://www.abcmusicstudio.org),
where it has run in production since 2026, with everything specific to that
app left out. Each package says in its doc comment which file it was
copied from.

| Package | What it does |
|---|---|
| [`migrate`](#migrate) | Applies numbered `.sql` files to a schema, once each, and lists what is pending |
| [`pgcore`](#pgcore) | A pgx pool with schema and table helpers, identifier quoting, transactions |
| [`auth`](#auth) | RSA password transport, bcrypt passwords in Postgres, one-shot tokens |
| [`locks`](#locks) | Per-key locks: in-process, Postgres advisory, file (`flock`) |
| [`scheduler`](#scheduler) | Runs one job on a daily or weekly schedule, catching up a missed run |

Every package logs through a small `Logger` interface you provide, or
nothing at all when you pass `nil`. No global state, no `init()`.

---

## migrate

Keeps a schema's structure in step with the code. You write numbered files:

```
migrations/
  001_create_things.sql
  002_add_name.sql
```

`%SCHEMA%` in a file is replaced by the schema's name, so one set of files
serves many schemas (one per tenant, for example). Write `"%SCHEMA%".table`
for a table and `'%SCHEMA%'` where a string is expected:

```sql
-- 002_add_name.sql
ALTER TABLE "%SCHEMA%".things ADD COLUMN IF NOT EXISTS name text;
```

```go
db, _ := pgcore.Open(ctx, os.Getenv("DATABASE_URL"))

res, err := migrate.Run(db.Migrations(ctx, "public"), "migrations", logger)
// res.Applied: the files applied now, in order; res.Skipped: already there
```

- Files run in name order; number them (`001_`, `002_`…).
- Each schema records what it has applied in its own table, `db_upgrades`
  (`filename VARCHAR(255) PRIMARY KEY, applied_at TIMESTAMP DEFAULT NOW()`).
  Never change that table: a database upgraded by another copy of this code
  must read the same.
- Run stops at the first failing file. The files before it stay applied and
  recorded; fix the file and run again.
- The schema name is pasted into the files as is, so `Run` and `Pending`
  accept only what `pgcore.ValidSchemaName` accepts (letters, digits,
  `. _ - + @`, at most 63 bytes), minus `--`: such a name cannot end a
  quoted string, start a comment or add a statement wherever it lands.
- Write files that can run twice (`IF NOT EXISTS`): a crash between applying
  a file and recording it will run it again.

**A second process on the same database** (a staging server, a read replica
of the app) should never apply migrations. It checks instead, and refuses to
start on a schema the primary has not upgraded:

```go
pending, err := migrate.Pending(db.Migrations(ctx, schema), "migrations")
if len(pending) > 0 {
    log.Fatalf("schema %s lacks %v: upgrade the primary first", schema, pending)
}
```

`Pending` writes nothing, and a schema with no `db_upgrades` table reads as
having applied nothing.

Not using pgcore? Implement `migrate.DB` (three methods), or wrap your own
functions with `migrate.Funcs{ExecFunc, ExistsFunc, SchemaName}`.

## pgcore

```go
db, err := pgcore.Open(ctx, "postgres://user:pass@localhost/app") // pings too
defer db.Close()

created, err := db.CreateSchema(ctx, "alice@example.com") // false if it existed
ok, err := db.SchemaExists(ctx, "alice@example.com")
ok, err  = db.TableExists(ctx, "alice@example.com", "things")
n, err  := db.TableCount(ctx, "alice@example.com")
all, err := db.Schemas(ctx)                 // without pg_* and information_schema
err = db.DropSchema(ctx, "alice@example.com") // CASCADE; a missing one is fine;
                                              // public, information_schema, pg_* refused

err = db.InTx(ctx, func(tx pgx.Tx) error { /* commit on nil, roll back otherwise */ })
```

`db.Pool` is the plain `*pgxpool.Pool` for everything else.

**Names that come from users.** A schema named after an account is user
input, and it ends up inside SQL everywhere. Two defences, used together:

- `ValidSchemaName` accepts only what an email address needs: letters,
  digits and `. _ - + @`, at most 63 bytes (Postgres silently truncates
  longer names, which would let two accounts share one). `CreateSchema`
  refuses anything else.
- `QuoteIdent` (`"name"`, inner quotes doubled) and `QuoteLiteral`
  (`'text'`) for the places SQL parameters cannot reach, such as DDL.

Every method returns its own error: nothing is carried from one call to the
next.

## auth

Three independent pieces. The login flow itself (what a user row holds,
roles, activation rules) stays in your app.

### Encryptor: passwords on the wire

The browser encrypts the password with the server's public key, so it is
never sent in clear text, even across a proxy that ends TLS.

```go
var enc auth.Encryptor
if err := enc.LoadPEM(string(keyFileBytes)); err != nil { // keep the key in a file, chmod 600
    enc.Generate()
    pem, _ := enc.PrivateKeyPEM()
    os.WriteFile(keyFile, []byte(pem), 0o600)
}
pub, _ := enc.PublicKeyPEM()          // send this to the browser
plain, err := enc.Decrypt(fromBrowser)
```

Format: the text is base64-encoded, encrypted with RSA-OAEP (SHA-256, 2048-bit key),
and base64-encoded again. This is what AbcMusicStudio's browser code does,
with [node-forge](https://github.com/digitalbazaar/forge) (which reads the
PKCS#1 `RSA PUBLIC KEY` PEM directly):

```js
import forge from "node-forge";

const key = forge.pki.publicKeyFromPem(publicKeyPem);
const inner = btoa(String.fromCharCode(...new TextEncoder().encode(password))); // base64 of the UTF-8 text
const sealed = forge.util.encode64(key.encrypt(inner, "RSA-OAEP", { md: forge.md.sha256.create() }));
// send `sealed`; the server calls enc.Decrypt(sealed)
```

### Passwords: bcrypt, kept by Postgres

Hashing is done by pgcrypto (`CREATE EXTENSION IF NOT EXISTS pgcrypto;`),
so the hash never leaves the database.

```go
pw := auth.Passwords{Pool: db.Pool, Table: "public.users", EmailColumn: "email", PasswordColumn: "password"}
err := pw.Set(ctx, "alice@example.com", plain)      // crypt($2, gen_salt('bf', 12))
ok, err := pw.Check(ctx, "alice@example.com", plain) // false for an unknown user too
```

- `Set` uses bcrypt cost 12 (`auth.DefaultCost`; set `Cost` for another, 10
  at least). pgcrypto's own default, 6, is too cheap. Hashes made at any
  cost still check.
- `Check` always runs one bcrypt computation at the configured cost,
  against a fresh salt when the user is unknown, so neither the answer nor
  its timing tells which addresses have accounts.
- A hash made at a lower cost still checks, and is rehashed at the
  configured cost on that successful check, only if it is still the hash
  just checked (a password changed meanwhile is never overwritten). Until every such hash is gone,
  those accounts answer faster: rate-limit your login endpoint anyway.

### Tokens: one-shot links

For password-reset and signup-confirmation mails. A token is 32 random
bytes in hex, usable once before its expiry. The table stores only its
SHA-256, so a leaked backup holds no working link.

```go
resets := auth.Tokens{Pool: db.Pool, Table: "public.password_reset_tokens", TTL: time.Hour}
resets.EnsureTable(ctx)

token, err := resets.Issue(ctx, "alice@example.com") // put it in the link
email, err := resets.Consume(ctx, token)             // auth.ErrInvalidToken if unknown, used or expired
```

When spending the token must go with another write, use `ConsumeThen`: both
commit together or neither does, so a failure never leaves a used link
next to an account that was not activated:

```go
confirm := auth.Tokens{Pool: db.Pool, Table: "public.signup_tokens", TTL: 7 * 24 * time.Hour}
email, err := confirm.ConsumeThen(ctx, token, func(tx pgx.Tx, email string) error {
    _, err := tx.Exec(ctx, `UPDATE public.users SET active = true WHERE email = $1`, email)
    return err
})
```

`Issued(ctx, email)` returns how many links an address has been sent and
when the last one was, so you can cap resends. (AbcMusicStudio allows 3, 10
minutes apart: a signup form that mails a link is otherwise a way to flood
somebody else's inbox.)

Good practice the package leaves to you: answer a reset request the same
way whether the address exists or not, so the form cannot be used to find
out which addresses have accounts.

## locks

For work on one key (an account, a file) that must not run twice at once,
even across processes.

```go
var perAccount locks.Keyed // one mutex per key, created on first use

// This process only:
unlock := perAccount.Lock("alice@example.com")
defer unlock()

// Every process using the same database:
unlock, err := locks.Advisory(ctx, db.Pool, &perAccount, "billing:alice@example.com", logger)
if err != nil {
    return err // not locked: do not go on
}
defer unlock()

// Every process sharing a directory (Unix):
unlock, err := locks.File("/srv/app/locks", &perAccount, "alice@example.com")
defer unlock()
```

- `Advisory` takes the in-process mutex first, so waiting goroutines do not
  each hold a pooled connection, then
  `pg_advisory_lock(hashtextextended(key, 0))` on one connection until
  unlock. If the lock cannot be taken it returns the error, with the mutex
  released. `AdvisoryOrLocal` falls back to the mutex alone, with a log
  line, only when every connection attempt (one per host in the
  connection string) failed definitely: connection refused, no route,
  unknown host. Anything the server answered, a timeout, a cancelled
  context or an exhausted pool is returned. Use it only when everything inside writes to that same
  database, so it would fail the same way. Two programs serialize on the same key only
  if they spell it identically.
- `File` takes an exclusive `flock` on `dir/.<key>.lock`, refusing a key
  that is empty, `.`, `..`, or holds `/` or NUL, and never following a
  symbolic link. The lock file is
  never deleted, since deleting a file another process is holding or
  waiting on would let both of them in. Keep it outside anything the locked
  work may delete.
- `AdvisoryXact(ctx, tx, key)` takes the same lock inside a transaction,
  released at commit or rollback. It hashes the key exactly as `Advisory`
  does, so the two exclude each other on one key. Never hash a key yourself
  (`hashtext` gives a different number, and the locks stop excluding each
  other): go through these functions.
- Name keys `<app or package>:<purpose>:<id>`, for example
  `appkit:migrate:alice@example.com` or `myapp:billing:alice@example.com`:
  the same resource always gets the same name, and two apps cannot collide
  by accident.
- `Keyed` never forgets a key: use it for accounts or schemas, not for
  unbounded keys.

## scheduler

Runs one job at a set minute, daily or weekly. The schedule and the last
run are kept by a `Store` you write (a table row, a file), so they survive
restarts and can be changed while the server runs.

```go
job := scheduler.JobFunc(func(ctx context.Context) (string, error) {
    name, err := backupEverything(ctx)
    return name, err // kept in LastRun.Filename
})
s := scheduler.New(myStore, scheduler.RealClock{}, job, logger)
s.Start(ctx)      // returns at once; stops when ctx is cancelled
s.Reconfigure()   // after the schedule changes: re-read it now
```

```go
type Store interface {
    LoadConfig(ctx) (scheduler.Config, error)   // {Enabled bool, Cron string}
    LoadLastRun(ctx) (scheduler.LastRun, error) // {At, Status "ok"|"error", Filename, Error}
    SaveLastRun(ctx, scheduler.LastRun) error
}
```

- **Schedule:** five cron fields, of which only minute, hour and weekday are
  used: `"0 3 * * *"` runs every day at 03:00, `"30 2 * * 0"` on Sundays at
  02:30. The time zone is the server's.
- **Missed runs:** if the server was down at the scheduled time, the job
  runs as soon as the scheduler starts.
- **No drift:** each wait runs until the next exact time, never for a fixed
  interval.
- **Failures:** a panicking job is caught, logged, and the scheduler
  restarts 30 seconds later. A store that cannot be read is retried every 30
  seconds. A disabled schedule is re-read every 5 minutes.
- **Testing:** `Clock` can be replaced; the tests drive time with a fake
  clock and never sleep.

---

## Tests

```
go test -race ./...
```

The tests that need Postgres skip themselves unless
`APPKIT_TEST_DATABASE_URL` is set. They create and drop their own schemas
(`appkit-test…`), so point them at a development database, never a
production one:

```
APPKIT_TEST_DATABASE_URL="postgres:///mydb?host=/tmp&user=me" go test -race ./...
```

`auth`'s tests need the pgcrypto extension available in that database.

## Versions

Tags follow semantic versioning. Until `v1.0.0`, a minor version (`v0.2.0`)
may change the API; a patch version (`v0.1.1`) never does. Pin a version in
your `go.mod` and move on purpose.

To work on appkit and an app together without tagging, put a `go.work`
beside both, and never commit it:

```
go work init ./myapp ./appkit
```

## Secrets

Nothing secret belongs here: credentials, keys and tokens live in each
app's own files. `.gitignore` refuses `*.json`, `*.key` and `*.pem` outside
`testdata/`, and the tests generate their keys at run time.

## Independent Go modules

These optional modules require Go 1.25 or later. Each has its own go.mod, tests
and release tags. Install only the modules you use. Each example assumes the
corresponding package import and runs inside a function.

### [agentrunner](agentrunner) — one-shot Codex CLI execution

Install with `go get github.com/jymen/appkit/agentrunner@v0.1.0`.
Share one runner per concurrency slot. A scheduler job can call Run with
its own context. Scheduling, retries and cross-process locks stay outside.

```go
runner := &agentrunner.Runner{Timeout: 90 * time.Second}
result, err := runner.Run(ctx, agentrunner.Request{
    Instructions: "Summarize the supplied text.",
    Task: text,
    Schema: json.RawMessage(`{"type":"object","properties":{"summary":{"type":"string"}},"required":["summary"],"additionalProperties":false}`),
})
if err != nil {
    return err
}
return json.Unmarshal(result.Message, &summary)
```

Requires an authenticated Codex CLI (tested with 0.180.0). The default
executable is codex on PATH. Set Executable to a trusted absolute path
for services. The default timeout is two minutes. Concurrent calls on the
same instance return ErrBusy. Cancellation targets the CLI process.

Instructions are trusted prompt text, not a named subagent. Runs use an
ephemeral read-only CLI session in a temporary directory, passing only
HOME, PATH and a private TMPDIR. This is not filesystem isolation. Use a
dedicated account for unattended jobs. No raw event log or stderr is
returned. LiveSearch defaults to false. Enabling it requires a completed
web search event (ErrNoSearch otherwise). Check evidence independently.

The CLI receives the JSON schema. The runner checks JSON object syntax,
not schema conformance. Validate domain fields before use. Limits are
8 MiB of CLI events and 1 MiB of final JSON. Invalid output returns
ErrOutput. Live execution can consume account quota. Tests use a fake CLI.

### [localapi](localapi) — authenticated loopback HTTP

```sh
go get github.com/jymen/appkit/localapi@v0.1.0
```

```go
mux := http.NewServeMux()
mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
    w.WriteHeader(http.StatusNoContent)
})
srv, err := localapi.New(8181, os.Getenv("SERVICE_TOKEN"), mux)
if err != nil {
    return err
}
return srv.ListenAndServe()
```

New binds the server address to 127.0.0.1 and configures HTTP timeouts.
Use a random service token of at least 32 characters without whitespace.
Clients send it as an Authorization bearer token. Missing or invalid tokens
receive HTTP 401. Keep tokens out of logs and browsers. This helper is for
local services and does not provide TLS or end-user authentication.

### [atomicfile](atomicfile) — atomic file replacement

```sh
go get github.com/jymen/appkit/atomicfile@v0.1.0
```

```go
return atomicfile.WriteFileAtomic("state.json", data, 0o600)
```

Create the parent directory first. The writer flushes a temporary sibling,
sets the requested permissions and renames it over the destination. It does
not lock concurrent writers or sync the parent directory.

### [pgupgrade](pgupgrade) — transactional PostgreSQL upgrades

```sh
go get github.com/jymen/appkit/pgupgrade@v0.2.0
```

Given a pgcore.DB pointer named db, a context ctx and a trusted fs.FS named
scripts rooted at your SQL directory (use fs.Sub for embedded directories):

```go
dir, err := pgupgrade.Directory(scripts)
if err != nil {
    return err
}
defer os.RemoveAll(dir)
pending, err := pgupgrade.Pending(ctx, db, "public", dir)
if err != nil {
    return err
}
log.Printf("Pending migrations: %v", pending)
return pgupgrade.Apply(ctx, db, "public", dir)
```

Use a flat directory of nonempty files such as 001_init.sql and 002_index.sql.
Apply takes a transaction-scoped advisory lock on `pgupgrade.LockKey(schema)`
(`appkit:migrate:<schema>`, through `locks.AdvisoryXact`, so any program
holding that key with `locks.Advisory` makes Apply wait), sets the schema search path
and uses Appkit migrate to update the schema and db_upgrades together. Keep
applied filenames immutable. Scripts must support transactions and leave
transaction control to the caller. Pending is advisory and can report a
script as pending on a history read error. Ready(ctx, db, schema, scripts)
checks all filenames and returns a boolean and an error. RunTx is for callers
that already own the transaction, lock and search path.

### Testing and releasing the independent modules

Run these checks from the repository root in addition to the root test suite:

```sh
go -C agentrunner test -race -vet=all ./...
go -C localapi test -vet=all ./...
go -C atomicfile test -vet=all ./...
go -C pgupgrade test -vet=all ./...
```

Use directory-prefixed Git tags such as localapi/v0.1.0, atomicfile/v0.1.0
and pgupgrade/v0.1.0. The root module has its own release cycle.

## Contributing a package

appkit is shared by several Go applications. Any of them may add a package
it has made generic; every application, AbcMusicStudio's backend included,
is free to use any package here.

- **Generic only.** No application's name, tables, paths, users or
  business rules. Anything that differs between applications is a
  parameter, an interface or a callback.
- **No secrets.** Credentials, keys and tokens stay in each application's
  own files; tests generate what they need.
- **Reuse before adding.** Build on the packages already here (as
  `pgupgrade` builds on `migrate` and `pgcore`) rather than writing a second
  copy of the same thing.
- **Documented here.** Each package gets a section in this README: what it
  does, a short example, and what it guarantees or refuses.
- **Tested.** `go test -race` passes. Tests that need Postgres skip
  themselves unless `APPKIT_TEST_DATABASE_URL` is set, and clean up what
  they create.
- **Two shapes, pick one:**
  - a package of the root module (`migrate`, `pgcore`…): released with the
    root tag, `vX.Y.Z`;
  - an independent module with its own `go.mod` (`atomicfile`, `localapi`,
    `pgupgrade`): released with a tag carrying its folder,
    `pgupgrade/vX.Y.Z`, so it can move at its own pace.
- **Advisory locks go through `locks`** (`Advisory`, `AdvisoryXact`),
  never a hash written by hand, with keys named
  `<app or package>:<purpose>:<id>`: the same resource must hash to the
  same lock in every package.
- **Tags are never moved or deleted.** Applications pin them; a fix is a
  new version.
- **Breaking changes** bump the minor version while below `v1`, and say so
  in the commit message.

## Roadmap

Still in AbcMusicStudio, to come here once they are made generic:
`mail` (Resend sender, markdown layout), `pcloud` (WebDAV backups),
`paddle` (credentials and webhook signatures), `logging`.
