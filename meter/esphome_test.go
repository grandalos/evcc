package meter

import (
	"context"
	"maps"
	"testing"

	"github.com/evcc-io/evcc/api"
	"github.com/evcc-io/evcc/util/templates"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
)

func TestESPHomeTemplate(t *testing.T) {
	tmpl, err := templates.ByName(templates.Meter, "esphome-native")
	require.NoError(t, err)
	keyIndex, key := tmpl.ParamByName("encryptionKey")
	powerIndex, power := tmpl.ParamByName("power")
	require.GreaterOrEqual(t, keyIndex, 0)
	require.Greater(t, powerIndex, keyIndex)
	require.False(t, key.Required)
	require.True(t, power.Required)
	render := func(extra map[string]any) map[string]any {
		values := map[string]any{"usage": "grid", "host": "127.0.0.1", "power": "Net Power"}
		maps.Copy(values, extra)
		b, _, err := tmpl.RenderResult(templates.Meter, templates.RenderModeInstance, values)
		require.NoError(t, err)
		var res map[string]any
		require.NoError(t, yaml.Unmarshal(b, &res), string(b))
		delete(res, "type")
		return res
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	confPower := render(nil)
	require.Equal(t, "Net Power", confPower["power"].(map[string]any)["sensor"])
	m, err := NewConfigurableFromConfig(ctx, confPower)
	require.NoError(t, err)
	_, ok := api.Cap[api.MeterEnergy](m)
	require.False(t, ok)
	_, ok = api.Cap[api.PhaseCurrents](m)
	require.False(t, ok)
	values := map[string]any{"energy": "import", "returnEnergy": "export", "invert": true}
	for _, kind := range []string{"current", "power", "voltage"} {
		for _, phase := range []string{"L1", "L2", "L3"} {
			values[kind+phase] = kind + phase
		}
	}
	conf := render(values)
	require.Equal(t, true, conf["power"].(map[string]any)["invert"])
	require.Equal(t, "30s", conf["power"].(map[string]any)["timeout"])
	require.Equal(t, "2m", conf["energy"].(map[string]any)["timeout"])
	require.Equal(t, "2m", conf["returnenergy"].(map[string]any)["timeout"])
	require.Equal(t, "3m", render(map[string]any{"energy": "import", "energytimeout": "3m"})["energy"].(map[string]any)["timeout"])
	m, err = NewConfigurableFromConfig(ctx, conf)
	require.NoError(t, err)
	_, ok = api.Cap[api.MeterEnergy](m)
	require.True(t, ok)
	_, ok = api.Cap[api.MeterReturnEnergy](m)
	require.True(t, ok)
	_, ok = api.Cap[api.PhaseCurrents](m)
	require.True(t, ok)
	_, ok = api.Cap[api.PhaseVoltages](m)
	require.True(t, ok)
	_, ok = api.Cap[api.PhasePowers](m)
	require.True(t, ok)
	_, err = NewConfigurableFromConfig(ctx, render(map[string]any{"currentL1": "current"}))
	require.ErrorContains(t, err, "missing ESPHome sensor")
}
