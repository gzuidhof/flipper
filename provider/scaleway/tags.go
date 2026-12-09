package scaleway

import (
	"slices"
	"strconv"
	"strings"
)

// Tags with a special meaning to flipper, in `key=value` form.
const (
	tagKeyName          = "name"
	tagKeyResourceIndex = "resource_index"
	// tagKeyZone is the zone a regional IP prefers, e.g. `zone=fr-par-1`.
	tagKeyZone = "zone"
)

// hasAllTags returns true if tags contains every tag in want.
func hasAllTags(tags, want []string) bool {
	for _, w := range want {
		if !slices.Contains(tags, w) {
			return false
		}
	}
	return true
}

// hasAnyTag returns true if tags contains at least one tag in candidates.
func hasAnyTag(tags, candidates []string) bool {
	for _, c := range candidates {
		if slices.Contains(tags, c) {
			return true
		}
	}
	return false
}

// tagValue returns the value of the first `key=value` tag with the given key.
func tagValue(tags []string, key string) (string, bool) {
	for _, t := range tags {
		k, v, ok := strings.Cut(t, "=")
		if ok && k == key {
			return v, true
		}
	}
	return "", false
}

// resourceIndexFromTags returns the value of the `resource_index` tag, or -1 if missing or invalid.
func resourceIndexFromTags(tags []string) int {
	v, ok := tagValue(tags, tagKeyResourceIndex)
	if !ok {
		return -1
	}
	index, err := strconv.Atoi(v)
	if err != nil || index < 0 {
		return -1
	}
	return index
}
