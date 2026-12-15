// Package render evaluates configuration values and prepares files before boot.
package render

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/template"
)

// Directory maps matching source templates to a destination tree.
type Directory struct {
	Source      string
	Destination string
	Extension   string
	Enabled     *bool
	Overwrite   *bool
	Chmod       fs.FileMode
	DirChmod    fs.FileMode `yaml:"dir_chmod"`
	Fatal       *bool
}

// Evaluate expands a Go template with the configured string and environment helpers.
func Evaluate(value string) (string, error) {
	if !strings.Contains(value, "{{") {
		return value, nil
	}
	funcs := template.FuncMap{
		"env": os.Getenv, "b64enc": func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) },
		"b64dec":  func(s string) (string, error) { b, e := base64.StdEncoding.DecodeString(s); return string(b), e },
		"toUpper": strings.ToUpper, "toLower": strings.ToLower, "trim": strings.TrimSpace,
		"join": strings.Join, "replace": strings.ReplaceAll, "hasPrefix": strings.HasPrefix,
		"hasSuffix": strings.HasSuffix, "contains": strings.Contains,
		"toJSON":   func(v any) (string, error) { b, e := json.Marshal(v); return string(b), e },
		"fromJSON": func(s string) (any, error) { var v any; err := json.Unmarshal([]byte(s), &v); return v, err },
		"itoa":     strconv.Itoa, "atoi": strconv.Atoi, "atob": strconv.ParseBool,
		"toInt": func(v any) (int, error) { return strconv.Atoi(fmt.Sprint(v)) },
	}
	t, err := template.New("value").Option("missingkey=error").Funcs(funcs).Parse(value)
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	err = t.Execute(&out, map[string]any{})
	return out.String(), err
}

// Prepare evaluates the same inputs for validation and boot. Dry runs retain
// generated env files in memory so they can be checked before they exist.
func Prepare(dirs []Directory, dryRun bool) (map[string]string, error) {
	generated := make(map[string]string)
	for _, d := range dirs {
		if d.Enabled != nil && !*d.Enabled {
			continue
		}
		if err := d.walk(dryRun, generated); err != nil {
			if d.Fatal == nil || *d.Fatal {
				return nil, fmt.Errorf("render %s: %w", d.Source, err)
			}
			slog.Warn("template skipped", "source", d.Source, "error", err)
		}
	}
	return generated, nil
}

func (d Directory) walk(dryRun bool, generated map[string]string) error {
	if d.Source == "" || d.Destination == "" {
		return errors.New("template source and destination are required")
	}
	if d.Extension == "" {
		d.Extension = ".template"
	}
	if !strings.HasPrefix(d.Extension, ".") {
		d.Extension = "." + d.Extension
	}
	if d.Chmod == 0 {
		d.Chmod = 0o644
	}
	if d.DirChmod == 0 {
		d.DirChmod = 0o755
	}
	return filepath.WalkDir(d.Source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), d.Extension) {
			return nil
		}
		return d.renderFile(path, dryRun, generated)
	})
}

func (d Directory) renderFile(path string, dryRun bool, generated map[string]string) error {
	rel, err := filepath.Rel(d.Source, path)
	if err != nil {
		return err
	}
	output := strings.TrimSuffix(rel, d.Extension)
	if !filepath.IsLocal(output) || filepath.Base(output) == "." || filepath.Base(output) == ".." {
		return fmt.Errorf("invalid template output %q", output)
	}
	target := filepath.Join(d.Destination, output)
	if d.Overwrite != nil && !*d.Overwrite {
		if _, ok := generated[target]; ok {
			return nil
		}
		if _, statErr := os.Stat(target); statErr == nil {
			return nil
		} else if !os.IsNotExist(statErr) {
			return statErr
		}
	}
	data, err := fs.ReadFile(os.DirFS(d.Source), rel)
	if err != nil {
		return err
	}
	value, err := Evaluate(string(data))
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if !dryRun {
		if err = d.write(output, value); err != nil {
			return err
		}
	}
	generated[target] = value
	return nil
}

func (d Directory) write(output, value string) error {
	if err := os.MkdirAll(d.Destination, d.DirChmod); err != nil {
		return err
	}
	root, err := os.OpenRoot(d.Destination)
	if err != nil {
		return err
	}
	defer root.Close()
	if err = root.MkdirAll(filepath.Dir(output), d.DirChmod); err != nil {
		return err
	}
	return root.WriteFile(output, []byte(value), d.Chmod)
}
