package cfgmodel

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func validScalewayGroup() GroupConfig {
	return GroupConfig{
		ID:          "test",
		DisplayName: "Test",
		Provider:    "scaleway",
		Scaleway: &ScalewayProviderConfig{
			AccessKey: "SCWXXXXXXXXXXXXXXXXX",
			SecretKey: "11111111-1111-1111-1111-111111111111",
			ProjectID: "22222222-2222-2222-2222-222222222222",
			Zones:     []string{"fr-par-1"},
			FloatingIPs: ScalewaySelector{
				Tags:        []string{"role=lb-floating-ip"},
				ExcludeTags: []string{"flipper_disable"},
			},
			Servers: ScalewaySelector{Tags: []string{"role=lb"}},
		},
	}
}

func TestScalewayGroupConfigValidate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		modify func(c *GroupConfig)
		valid  bool
	}{
		{name: "valid", modify: func(_ *GroupConfig) {}, valid: true},
		{name: "missing_config", modify: func(c *GroupConfig) { c.Scaleway = nil }},
		{name: "missing_access_key", modify: func(c *GroupConfig) { c.Scaleway.AccessKey = "" }},
		{name: "missing_secret_key", modify: func(c *GroupConfig) { c.Scaleway.SecretKey = "" }},
		{name: "invalid_project_id", modify: func(c *GroupConfig) { c.Scaleway.ProjectID = "123" }},
		{name: "project_id_not_canonical", modify: func(c *GroupConfig) {
			c.Scaleway.ProjectID = "22222222222222222222222222222222"
		}},
		{name: "missing_zones", modify: func(c *GroupConfig) { c.Scaleway.Zones = nil }},
		{name: "invalid_zone", modify: func(c *GroupConfig) { c.Scaleway.Zones = []string{"paris"} }},
		{name: "unknown_zone", modify: func(c *GroupConfig) { c.Scaleway.Zones = []string{"xx-abc-9"} }},
		{name: "zones_in_one_region", modify: func(c *GroupConfig) {
			c.Scaleway.Zones = []string{"fr-par-1", "fr-par-2"}
		}, valid: true},
		{name: "zones_in_different_regions", modify: func(c *GroupConfig) {
			c.Scaleway.Zones = []string{"fr-par-1", "nl-ams-1"}
		}},
		{name: "missing_server_tags", modify: func(c *GroupConfig) { c.Scaleway.Servers.Tags = nil }},
		{name: "empty_floating_ip_tag", modify: func(c *GroupConfig) { c.Scaleway.FloatingIPs.Tags = []string{""} }},
		{name: "empty_exclude_tag", modify: func(c *GroupConfig) { c.Scaleway.Servers.ExcludeTags = []string{""} }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := validScalewayGroup()
			tt.modify(&c)
			err := c.Validate()
			if tt.valid {
				assert.NoError(t, err)
			} else {
				assert.Error(t, err)
			}
		})
	}
}
