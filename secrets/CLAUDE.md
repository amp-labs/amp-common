# Package: secrets

Credentials that can be rotated while the process runs. A `Source` delivers each new version of a set of
credentials to a `Store`; code follows the credentials it uses and reads them at each use, so a rotation
reaches the next request without a restart.

## Usage

```go
// Where the client is built: read the startup value as before, then follow it.
key, err := envutil.String(ctx, apiKeyEnv).Value()
apiKey := secrets.Follow(apiKeyEnv, key)

// At each use (a request, an RPC, a new connection): ~5 ns, no lock, no allocation.
req.Header.Set("Authorization", "Bearer "+apiKey.Value())

// Values that must match, such as a user and its password: read them from one snapshot.
snap := password.Current()
cfg.User, cfg.Password = user.ValueIn(snap), password.ValueIn(snap)

// Tests and values that never rotate.
client := &Client{APIKey: secrets.Fixed("test-key")}

// At startup, the service runs a Source (the server's watches its Kubernetes Secret).
future.AsyncContext(ctx, func(ctx context.Context) { _ = secrets.Default().Watch(ctx, src) })

// For tools: what the process uses, by fingerprint, never a value (mount at /debug/secrets).
mux.Handle("/debug/secrets", secrets.Handler())
```

## Rules

- Until a Source applies a version, and wherever nothing is watched (laptops, tests), a Secret returns the value
  given to `Follow`.
- A key that disappears from the Source or becomes empty keeps its last value: removing a credential takes a
  restart, so a bad edit cannot blank one in running processes.
- Re-delivering the version in place changes nothing; a new version with the same values is recorded (Status shows
  the process caught up) without counting as a change.
- `Status` and the metrics carry `Fingerprint(name, value)`, a 48-bit SHA-256 digest: fine for random credentials,
  never for something a person chose.

## Gotchas

- Calling `Value` once and copying the result into a client defeats the package: keep the `*Secret`.
- `Follow` takes a lock and registers the key; call it where the client is built, not per request.
- Only the `Default` store exports metrics (`secrets_*`); stores from `NewStore` are for tests.
- A credential a long-lived connection authenticates once (a TLS client certificate, a database password) changes
  only on the next connection; the consumer decides when to reconnect.
