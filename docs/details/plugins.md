# Plugins

Remco supports backends as plugins.
There is no requirement that plugins be written in Go.
Every language that can provide a JSON-RPC API is ok.

Example: [env plugin](../plugins/env-plugin-example.md).

## Google Cloud Secret Manager

The optional [Secret Manager plugin](https://github.com/HeavyHorst/remco/tree/master/plugins/gcp-secret-manager) runs as a separate executable. It uses Application Default Credentials and polls the latest version of each named UTF-8 secret. Grant the workload access only to the secrets it needs.

```toml
[[resource.backend.plugin]]
  path = "/etc/remco/plugins/gcp-secret-manager"
  keys = ["/db-password"]
  interval = 60
  [resource.backend.plugin.config]
    project = "my-project"
```

Use `{{ getv("/db-password") }}` in the template. Keep `watch` disabled and restrict permissions on rendered files that contain secrets.
