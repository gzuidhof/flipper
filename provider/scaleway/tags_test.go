package scaleway

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestResourceIndexFromTags(t *testing.T) {
	t.Parallel()

	assert.Equal(t, -1, resourceIndexFromTags(nil))
	assert.Equal(t, -1, resourceIndexFromTags([]string{"role=lb"}))
	assert.Equal(t, 2, resourceIndexFromTags([]string{"role=lb", "resource_index=2"}))
	assert.Equal(t, -1, resourceIndexFromTags([]string{"resource_index=abc"}))
	assert.Equal(t, -1, resourceIndexFromTags([]string{"resource_index=-3"}))
	assert.Equal(t, -1, resourceIndexFromTags([]string{"resource_index"}))
}

func TestTagMatching(t *testing.T) {
	t.Parallel()

	tags := []string{"role=lb", "environment=dev", "flipper_disable"}

	assert.True(t, hasAllTags(tags, []string{"role=lb", "environment=dev"}))
	assert.True(t, hasAllTags(tags, nil))
	assert.False(t, hasAllTags(tags, []string{"role=lb", "environment=prod"}))

	assert.True(t, hasAnyTag(tags, []string{"flipper_disable"}))
	assert.False(t, hasAnyTag(tags, []string{"flipper_disable=true"}))
	assert.False(t, hasAnyTag(tags, nil))

	v, ok := tagValue(tags, "environment")
	assert.True(t, ok)
	assert.Equal(t, "dev", v)
	_, ok = tagValue(tags, "flipper_disable")
	assert.False(t, ok)
}
