package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/HeavyHorst/remco/pkg/template"
)

// Expand at configuration load time so each match follows the normal renderer
// lifecycle, including per-file checks and resource-level reloads.
func (c *Configuration) expandTemplates() error {
	reserved := make(map[string]bool)
	var generated []*template.Renderer
	for i := range c.Resource {
		r := &c.Resource[i]
		var expanded []*template.Renderer
		for _, spec := range r.Template {
			files, err := templateFiles(spec.Src)
			if err != nil {
				return fmt.Errorf("template %q: %w", spec.Src, err)
			}
			if files == nil {
				expanded = append(expanded, spec)
				reserved[templatePath(spec.Dst)] = true
				continue
			}
			if spec.Dst == "" {
				return fmt.Errorf("template %q needs a destination directory", spec.Src)
			}
			if info, err := os.Stat(spec.Dst); err == nil && !info.IsDir() {
				return fmt.Errorf("template %q: destination %q is not a directory", spec.Src, spec.Dst)
			}
			for _, file := range files {
				name := strings.TrimSuffix(filepath.Base(file), ".tmpl")
				if name == "" || name == "." || name == ".." {
					return fmt.Errorf("invalid output name for template %q", file)
				}
				item := *spec
				item.Src = file
				item.Dst = filepath.Join(spec.Dst, name)
				expanded = append(expanded, &item)
				generated = append(generated, &item)
			}
		}
		for _, item := range expanded {
			reserved[templatePath(item.Src)] = true
			if target, err := filepath.EvalSymlinks(item.Src); err == nil {
				reserved[templatePath(target)] = true
			}
		}
		r.Template = expanded
	}
	for _, item := range generated {
		dst := templatePath(item.Dst)
		if reserved[dst] {
			return fmt.Errorf("template %q: conflicting destination %q", item.Src, item.Dst)
		}
		reserved[dst] = true
	}
	return nil
}

// Compare relative and absolute paths, including existing directory aliases.
func templatePath(name string) string {
	if abs, err := filepath.Abs(name); err == nil {
		name = abs
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(name)); err == nil {
		return filepath.Join(dir, filepath.Base(name))
	}
	return filepath.Clean(name)
}

// A nil result denotes a literal source file, including paths with brackets.
func templateFiles(src string) ([]string, error) {
	var matches []string
	if info, err := os.Stat(src); err == nil && info.IsDir() {
		entries, err := os.ReadDir(src)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".tmpl") {
				matches = append(matches, filepath.Join(src, entry.Name()))
			}
		}
	} else if err == nil || !strings.ContainsAny(src, "*?[") {
		return nil, nil
	} else {
		matches, err = filepath.Glob(src)
		if err != nil {
			return nil, err
		}
	}
	files := matches[:0]
	for _, match := range matches {
		info, err := os.Stat(match)
		if err != nil {
			return nil, err
		}
		if info.Mode().IsRegular() {
			files = append(files, match)
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no matching template files")
	}
	slices.Sort(files)
	return files, nil
}
