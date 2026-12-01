package plugin

import (
	"context"
	"errors"
	"time"

	"github.com/evcc-io/evcc/util"
	"github.com/evcc-io/evcc/util/esphome"
)

func init() { registry.AddCtx("esphome", NewESPHomeFromConfig) }

// NewESPHomeFromConfig creates a numeric ESPHome Native API plugin.
func NewESPHomeFromConfig(ctx context.Context, other map[string]any) (Plugin, error) {
	cc := struct {
		esphome.Config `mapstructure:",squash"`
		Sensor, Unit   string
		Invert         bool
	}{Config: esphome.Config{Timeout: 30 * time.Second}}
	if err := util.DecodeOther(other, &cc); err != nil {
		return nil, err
	}
	if cc.Sensor == "" {
		return nil, errors.New("missing ESPHome sensor")
	}
	if cc.Timeout <= 0 {
		return nil, errors.New("ESPHome timeout must be positive")
	}
	conn, _, err := esphome.Acquire(ctx, cc.Config)
	if err != nil {
		return nil, err
	}
	return &ESPHome{get: func() (float64, error) {
		readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return conn.Read(readCtx, cc.Sensor, cc.Unit, cc.Timeout, cc.Invert)
	}}, nil
}

// ESPHome reads cached numeric sensor states.
type ESPHome struct{ get func() (float64, error) }

var _ FloatGetter = (*ESPHome)(nil)

// FloatGetter returns a fresh sensor value.
func (p *ESPHome) FloatGetter() (func() (float64, error), error) { return p.get, nil }
