package template

import (
	"bytes"
	"io/fs"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestEmbeddedFSContainsTemplates(t *testing.T) {
	files := make([]string, 0)

	err := fs.WalkDir(embedFS, ".", func(path string, d fs.DirEntry, _ error) error {
		if d.IsDir() {
			return nil
		}

		files = append(files, path)

		return nil
	})

	assert.NoError(t, err)
	assert.Greater(t, len(files), 0)
}

func TestEmbedTemplates(t *testing.T) {
	embedT := NewEmbedded()

	homePageTemplate := embedT.HomePage()

	sink := bytes.NewBuffer([]byte{})

	// Test that the template can be executed without error
	err := homePageTemplate.ExecuteTemplate(sink, HomePageData{})
	assert.NoError(t, err)
}

func TestAssetURLsAreVersioned(t *testing.T) {
	assets := fstest.MapFS{
		"styles.css":     {Data: []byte("body {}")},
		"logo-black.svg": {Data: []byte("<svg></svg>")},
		"logo-white.svg": {Data: []byte("<svg></svg>")},
	}
	sink := bytes.NewBuffer(nil)
	err := NewEmbedded().WithAssets(assets).HomePage().ExecuteTemplate(sink, HomePageData{})
	assert.NoError(t, err)
	assert.Regexp(t, `href="/static/styles.css\?v=[0-9a-f]{10}"`, sink.String())

	// Without assets, the URLs are not versioned.
	sink.Reset()
	err = NewEmbedded().HomePage().ExecuteTemplate(sink, HomePageData{})
	assert.NoError(t, err)
	assert.Contains(t, sink.String(), `href="/static/styles.css"`)
}

func TestEmbeddedPagesAreParsedOnce(t *testing.T) {
	e := NewEmbedded()
	first, err := e.HomePage().template()
	assert.NoError(t, err)
	second, err := e.HomePage().template()
	assert.NoError(t, err)
	assert.Same(t, first, second)

	// Templates from disk are parsed for every render, so they can be edited while the server runs.
	disk := New(embedFS)
	first, err = disk.HomePage().template()
	assert.NoError(t, err)
	second, err = disk.HomePage().template()
	assert.NoError(t, err)
	assert.NotSame(t, first, second)
}

func TestAssetVersionFollowsChanges(t *testing.T) {
	assets := fstest.MapFS{"styles.css": {Data: []byte("body {}"), ModTime: time.Unix(1, 0)}}
	p := NewEmbedded().WithAssets(assets).HomePage()
	before := p.assetURL("styles.css")
	assert.Equal(t, before, p.assetURL("styles.css"))

	assets["styles.css"] = &fstest.MapFile{Data: []byte("body { color: red }"), ModTime: time.Unix(2, 0)}
	assert.NotEqual(t, before, p.assetURL("styles.css"))
}
