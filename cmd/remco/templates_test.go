package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTemplateGlobOrder(t *testing.T) {
	t.Chdir(t.TempDir())
	want := []string{"a-b/one.tmpl", "a/two.tmpl"}
	for _, name := range want {
		if err := os.Mkdir(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := templateFiles("*/*.tmpl")
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %v, %v; want %v", got, err, want)
	}
}

func TestTemplateSourceSymlinkConflict(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("out", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("out/site.conf", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("out/site.conf", "site.conf.tmpl"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("config", []byte(`[[resource]]
[[resource.template]]
src = "*.tmpl"
dst = "out"`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewConfiguration("config"); err == nil || !strings.Contains(err.Error(), "conflicting destination") {
		t.Fatalf("expected source conflict, got %v", err)
	}
}

func TestTemplateExpansion(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ROOT", dir)
	t.Setenv("VALUE", "a$Q")
	t.Setenv("Q", "expanded")
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("b.conf.tmpl", "")
	write("a.conf.tmpl", "")
	write("other.txt", "")
	write("config", `include_dir = "$ROOT"
[[resource]]
name = "$$Q$$:$VALUE:${Q}:$${Q}"
[[resource.template]]
src = "${ROOT}/*.conf.tmpl"
dst = "$ROOT/conf"
mode = "0640"
make_directories = true
reload_cmd = "reload {{.dst}}"`)
	write("extra.toml", `[[template]]
src = "$ROOT"
dst = "$ROOT/other"
check_cmd = "echo $$Q"`)
	load := func() Configuration {
		t.Helper()
		cfg, err := NewConfiguration(filepath.Join(dir, "config"))
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := load()
	if got := cfg.Resource[0].Name; got != "$Q$:a$Q:expanded:${Q}" {
		t.Fatalf("unexpected expansion: %q", got)
	}
	for i, target := range []string{"conf", "other"} {
		items := cfg.Resource[i].Template
		if len(items) != 2 {
			t.Fatalf("expected two templates, got %d", len(items))
		}
		for j, name := range []string{"a.conf", "b.conf"} {
			item := items[j]
			if item.Src != filepath.Join(dir, name+".tmpl") || item.Dst != filepath.Join(dir, target, name) {
				t.Fatalf("unexpected mapping %s -> %s", item.Src, item.Dst)
			}
			if i == 0 && (!item.MkDirs || item.Mode != "0640" || item.ReloadCmd != "reload {{.dst}}") {
				t.Fatalf("lost template options: %+v", item)
			}
			if i == 1 && item.CheckCmd != "echo $Q" {
				t.Fatalf("unexpected included command: %q", item.CheckCmd)
			}
		}
	}
	write("c.conf.tmpl", "")
	if len(load().Resource[0].Template) != 3 {
		t.Fatal("reload missed new template")
	}
}

func TestInvalidTemplatePatterns(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ROOT", dir)
	for _, name := range []string{"app", "app.tmpl"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	for _, tc := range []struct{ pattern, dst, want string }{
		{"*.absent", "out", "no matching"},
		{"[", "out", "syntax"},
		{"app*", "out", "conflicting destination"},
		{"a?p", ".", "conflicting destination"},
		{"*.tmpl", "app", "not a directory"},
	} {
		config := filepath.Join(dir, "config")
		if err := os.WriteFile(config, []byte(`[[resource]]
[[resource.template]]
src = "$ROOT/`+tc.pattern+`"
dst = "`+tc.dst+`"`), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := NewConfiguration(config); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.pattern, err, tc.want)
		}
	}
}
