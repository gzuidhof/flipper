package template

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html/template"
	"io"
	"io/fs"

	"github.com/Masterminds/sprig/v3"
)

// PageTemplate is a template for a specific page.
type PageTemplate[T any] struct {
	name   string
	fs     fs.FS
	assets fs.FS
	globs  []string
}

func (p PageTemplate[T]) parse() (*template.Template, error) {
	t, err := template.New(p.name).
		Funcs(sprig.FuncMap()).
		Funcs(template.FuncMap{"asset": p.assetURL}).
		ParseFS(p.fs, p.globs...)
	if err != nil {
		return nil, fmt.Errorf("failed to parse templates for page %s: %w", p.name, err)
	}
	return t, nil
}

// ExecuteTemplate executes a template with the given data.
func (p PageTemplate[T]) ExecuteTemplate(wr io.Writer, data T) error {
	return p.ExecuteBlock(wr, p.name+".tmpl.html", data)
}

// ExecuteBlock executes a single named template (e.g. a block defined by the page) with the given data.
// This is useful to re-render part of a page.
func (p PageTemplate[T]) ExecuteBlock(wr io.Writer, name string, data T) error {
	t, err := p.parse()
	if err != nil {
		return err
	}

	blockTemplate := t.Lookup(name)
	if blockTemplate == nil {
		return fmt.Errorf("failed to find template %s for page %s", name, p.name)
	}

	err = blockTemplate.Execute(wr, data)
	if err != nil {
		return fmt.Errorf("failed to execute template %s for page %s: %w", name, p.name, err)
	}
	return nil
}

// assetURL returns the URL of a static asset, versioned by a hash of its contents when the assets are known.
func (p PageTemplate[T]) assetURL(name string) string {
	url := "/static/" + name
	if p.assets == nil {
		return url
	}
	content, err := fs.ReadFile(p.assets, name)
	if err != nil {
		return url
	}
	sum := sha256.Sum256(content)
	return url + "?v=" + hex.EncodeToString(sum[:5])
}
