package template

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"sync"
	"time"

	"github.com/Masterminds/sprig/v3"
	"github.com/gzuidhof/flipper/buildinfo"
)

// version is flipper's version for display: "dev" for builds without one.
func version() string {
	if v := buildinfo.Version(); v != "<unknown>" {
		return v
	}
	return "dev"
}

// PageTemplate is a template for a specific page.
type PageTemplate[T any] struct {
	name   string
	fs     fs.FS
	assets fs.FS
	globs  []string
	// parsed keeps the parsed templates, shared by every handle to the page. Nil if they are parsed for every
	// render.
	parsed *parsedPage
	// hashes keeps the versions of the assets, see assetURL. Nil to compute them for every render.
	hashes *sync.Map
}

// parsedPage is a page's templates, parsed once.
type parsedPage struct {
	once sync.Once
	t    *template.Template
	err  error
}

// assetHash is the version of an asset, for the file as it was when it was hashed.
type assetHash struct {
	modTime time.Time
	size    int64
	version string
}

// template returns the parsed templates of the page.
func (p PageTemplate[T]) template() (*template.Template, error) {
	if p.parsed == nil {
		return p.parse()
	}
	p.parsed.once.Do(func() { p.parsed.t, p.parsed.err = p.parse() })
	return p.parsed.t, p.parsed.err
}

func (p PageTemplate[T]) parse() (*template.Template, error) {
	t, err := template.New(p.name).
		Funcs(sprig.FuncMap()).
		Funcs(template.FuncMap{"asset": p.assetURL, "version": version, "fullVersion": buildinfo.FullVersion}).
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
	t, err := p.template()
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

// assetURL returns the URL of a static asset, versioned by a hash of its contents when the assets are known. The
// hash is computed again only when the file's size or modification time changes, as it does for assets served
// from disk during development; embedded assets are hashed once.
func (p PageTemplate[T]) assetURL(name string) string {
	url := "/static/" + name
	if p.assets == nil {
		return url
	}
	info, err := fs.Stat(p.assets, name)
	if err != nil {
		return url
	}
	if p.hashes != nil {
		if h, ok := p.hashes.Load(name); ok {
			if h := h.(assetHash); h.modTime.Equal(info.ModTime()) && h.size == info.Size() { //nolint:forcetypeassert // Only assetHashes are stored.
				return url + "?v=" + h.version
			}
		}
	}
	content, err := fs.ReadFile(p.assets, name)
	if err != nil {
		return url
	}
	sum := sha256.Sum256(content)
	version := hex.EncodeToString(sum[:5])
	if p.hashes != nil {
		p.hashes.Store(name, assetHash{modTime: info.ModTime(), size: info.Size(), version: version})
	}
	return url + "?v=" + version
}
