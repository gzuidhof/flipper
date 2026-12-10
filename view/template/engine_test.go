package template

import (
	"bytes"
	"io/fs"
	"testing"
	"testing/fstest"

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
