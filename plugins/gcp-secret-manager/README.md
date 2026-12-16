# Google Cloud Secret Manager plugin for Remco

This optional backend is a separate executable and Go module. Remco starts it
over stdin/stdout JSON-RPC. Building Remco itself does not install the plugin.

From this directory, with Go 1.27 or later:

```sh
go build -o gcp-secret-manager .
sudo install -D -m 0755 gcp-secret-manager /etc/remco/plugins/gcp-secret-manager
```

Enable the Secret Manager API. The official Google client uses
[Application Default Credentials](https://cloud.google.com/docs/authentication/application-default-credentials)
available to the Remco process. Prefer an attached service account or Workload
Identity Federation. Grant `roles/secretmanager.secretAccessor` to that identity
**on each required secret**, not across the project. No list permission is needed.
Do not put credentials or secret values in the resource file.

## Example resource

```toml
[[template]]
  src = "/etc/remco/templates/db-password.tmpl"
  dst = "/run/myapp/db-password"
  mode = "0600"

[backend]
  [[backend.plugin]]
    path = "/etc/remco/plugins/gcp-secret-manager"
    keys = ["/db-password"]
    watch = false
    interval = 60
    [backend.plugin.config]
      project = "my-project"
```

Use `{{ getv("/db-password") }}` in `db-password.tmpl`. Template whitespace,
including a trailing newline, becomes part of the file. Restrict access to the
output directory and file: they contain plaintext. The plugin suppresses SDK
logs and raw client errors, but errors can identify the secret by name.

`project` is a project ID or a quoted project number. Put individual global
secret IDs in `keys`, with or without a leading slash. Leave `prefix` unset.
There is no discovery, wildcard lookup or native watch. Remco polls every
`interval` seconds. Each poll reads `versions/latest` for each key, so rotation
does not require restarting the plugin. Values must be UTF-8 and are not trimmed.
If any read fails, a checksum fails, or the 30-second batch deadline expires,
the plugin returns an error instead of partial results.

## Offline tests

Run `go mod download` once to cache dependencies, then `GOPROXY=off go test -race ./...`.
Tests use a fake Secret Manager client and an in-memory JSON-RPC connection.
They do not require Google credentials or a cloud project.
