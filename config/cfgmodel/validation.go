package cfgmodel

import (
	"errors"
	"time"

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
