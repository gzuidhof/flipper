// Package template provides templates for rendering HTML pages.
package template

import (
	"embed"
	"errors"
	"io"
	"io/fs"
	"sync"
)

//go:embed **/*.tmpl.html
var embedFS embed.FS

// ErrFailedToParse is an error that is returned when the templates fail to parse.
var ErrFailedToParse = errors.New("failed to parse templates")

// Templater is an interface for rendering templates.
type Templater[T any] interface {
	ExecuteTemplate(wr io.Writer, data T) error
}

// Engine is a Templater that uses embedded templates.
type Engine struct {
	fs fs.FS
	// assets are the static files, used to version their URLs. Nil if not known.
	assets fs.FS
	// pages are the parsed templates by page name (a *parsedPage), nil if they are parsed for every render.
	pages *sync.Map
	// hashes are the versions of the assets by name (an assetHash).
	hashes *sync.Map
}

// New creates a new template Engine. It parses the templates for every render, so changes to them show without a
// restart: meant for templates served from disk during development.
func New(fs fs.FS) *Engine {
	return &Engine{fs: fs, hashes: &sync.Map{}}
}

// WithAssets returns a copy of the engine that versions the URLs of static assets in the given file system, so
// browsers can cache them until they change. Templates link to an asset with {{ asset "styles.css" }}.
func (tfs *Engine) WithAssets(assets fs.FS) *Engine {
	e := *tfs
	e.assets = assets
	// Parsed templates link to the assets of the engine that parsed them.
	e.hashes = &sync.Map{}
	if e.pages != nil {
		e.pages = &sync.Map{}
	}
	return &e
}

// NewEmbedded creates a new template engine using the embedded templates. They can't change, so each page is
// parsed once.
func NewEmbedded() *Engine {
	e := New(embedFS)
	e.pages = &sync.Map{}
	return e
}

func getPageTemplate[T any](tfs *Engine, pagename string) PageTemplate[T] {
	globs := []string{
		"layout/base.tmpl.html",
		"layout/simple.tmpl.html",
		"component/*.tmpl.html",
		"page/" + pagename + ".tmpl.html",
	}
	p := PageTemplate[T]{
		name:   pagename,
		fs:     tfs.fs,
		assets: tfs.assets,
		globs:  globs,
		hashes: tfs.hashes,
	}
	if tfs.pages != nil {
		parsed, _ := tfs.pages.LoadOrStore(pagename, &parsedPage{})
		p.parsed = parsed.(*parsedPage) //nolint:forcetypeassert // Only parsedPages are stored.
	}
	return p
}

// Page returns a handle to the template for the page with the given name (page/<name>.tmpl.html).
// This lets other packages render their own pages with the shared layouts and components.
func Page[T any](tfs *Engine, name string) PageTemplate[T] {
	return getPageTemplate[T](tfs, name)
}

// HomePageData is the data needed to render the home page.
type HomePageData struct{}

// HomePage returns a handle to the template for the home page.
func (tfs *Engine) HomePage() PageTemplate[HomePageData] {
	return getPageTemplate[HomePageData](tfs, "home")
}
