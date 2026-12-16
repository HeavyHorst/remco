package template

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/go-hclog"
)

func TestRenderer(t *testing.T) {
	filters := t.TempDir()
	if err := os.WriteFile(filepath.Join(filters, "appendText.js"), []byte(`In + Param`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := RegisterCustomJsFilters(filters); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, source, want, wantErr string
	}{
		{
			name:   "RFC3339 ordering",
			source: `{{ dateRFC3339 > "1970-01-01" }} {{ dateRFC3339 < "1970-01-01" }} {{ dateRFC3339 == "1970-01-01" }}`,
			want:   "True False False",
		},
		{
			name:   "numeric strings",
			source: `{{ "10" > "9" }} {{ "10" > 9 }} {{ "10"|parseInt > 9 }} {{ unixTS|parseInt > 0 }}`,
			want:   "False False True True",
		},
		{
			name: "whitespace and escaping",
			source: `before
  {% if true %}
{{ value|appendText:"&c" }}
  {% endif %}
after`,
			want: "before\na&b&c\nafter",
		},
		{
			name:   "short circuit",
			source: `{{ false and fail() }} {{ true or fail() }}`,
			want:   "False True",
		},
		{
			name:    "macro error",
			source:  `{% macro read() %}{{ fail() }}{% endmacro %}{{ read() }}`,
			wantErr: "lookup failed",
		},
		{
			name:    "invalid numeric filter input",
			source:  `{{ "bad"|parseInt }}`,
			wantErr: "invalid syntax",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			r := Renderer{Src: filepath.Join(dir, "source"), Dst: filepath.Join(dir, "output"), logger: hclog.NewNullLogger()}
			if err := os.WriteFile(r.Src, []byte(tc.source), 0600); err != nil {
				t.Fatal(err)
			}
			funcs := newFuncMap()
			funcs["value"] = "a&b"
			funcs["fail"] = func() (string, error) { return "", errors.New("lookup failed") }
			err := r.createStageFile(funcs)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || r.stageFile != nil {
					t.Fatalf("expected %q without staged output, got %v, %v", tc.wantErr, err, r.stageFile)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(r.stageFile.Name())
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
