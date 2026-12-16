# Template resource

A template resource in remco consists of the following parts:

- **one optional exec command.**
- **one or many templates.**
- **one or many backends.**

!!! note
    It is not possible to use the same backend more than once per template resource. For example, it is not possible to use two different redis servers.

## Render a directory or a pattern

Set `src` to a directory to render its immediate `*.tmpl` files, or use a Go [filepath.Glob](https://pkg.go.dev/path/filepath#Glob) pattern to select files. In either case, `dst` is a directory. Remco processes files in lexical order, keeps each base name and removes a final `.tmpl` suffix.

```toml
[[resource.template]]
  src = "/etc/remco/templates/nginx/*.conf.tmpl"
  dst = "/etc/nginx/conf.d/"
  make_directories = true
  mode = "0640"
```

This maps `site.conf.tmpl` to `/etc/nginx/conf.d/site.conf`. A pattern that matches no files or produces conflicting destinations fails configuration loading. A literal source file still maps to the exact `dst` path.

Remco discovers files at startup and on `SIGHUP`. Removing a template does not delete an existing output file. Each match inherits the template's settings, including its check and reload commands. For one reload after a batch of changes, put `reload_cmd` on the resource instead.
