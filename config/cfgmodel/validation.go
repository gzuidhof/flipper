package cfgmodel

import (
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/scaleway/scaleway-sdk-go/scw"
)

func checkDuration(value interface{}) error {
	s, ok := value.(string)
	if !ok {
		return errors.New("must be a string")
	}

	if s == "" {
		return nil
	}

	_, err := time.ParseDuration(s)
	if err != nil {
		return errors.New("invalid duration")
	}
	return nil
}

func checkScalewayZone(value interface{}) error {
	s, ok := value.(string)
	if !ok {
		return errors.New("must be a string")
	}

	zone, err := scw.ParseZone(s)
	if err != nil {
		return errors.New("invalid zone")
	}
	if !zone.Exists() {
		return errors.New("unknown zone")
	}
	return nil
}

// checkScalewayZonesInOneRegion checks that all valid zones are in the same region.
// Invalid zones are reported by checkScalewayZone.
func checkScalewayZonesInOneRegion(value interface{}) error {
	zones, ok := value.([]string)
	if !ok {
		return errors.New("must be a list of strings")
	}

	var region scw.Region
	for _, s := range zones {
		zone, err := scw.ParseZone(s)
		if err != nil {
			continue
		}
		zoneRegion, err := zone.Region()
		if err != nil {
			continue
		}
		if region != "" && zoneRegion != region {
			return errors.New("zones must be in one region")
		}
		region = zoneRegion
	}
	return nil
}

// checkUUID checks for a UUID in its canonical form, e.g. "11111111-1111-1111-1111-111111111111".
func checkUUID(value interface{}) error {
	s, ok := value.(string)
	if !ok {
		return errors.New("must be a string")
	}
	if s == "" {
		return nil
	}

	if _, err := uuid.Parse(s); err != nil || len(s) != 36 {
		return errors.New("must be a valid UUID")
	}
	return nil
}
