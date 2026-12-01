package esphome

import (
	"encoding/base64"
	"net/url"
	"strconv"
	"testing"

	"github.com/evcc-io/evcc/db"
	"github.com/evcc-io/evcc/util/config"
	"github.com/evcc-io/evcc/util/templates"
	"github.com/stretchr/testify/require"
)

func TestDiscoveryConfigSavedKey(t *testing.T) {
	require.NoError(t, db.NewInstance("sqlite", ":memory:"))
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	saved, err := config.AddConfig(templates.Meter, map[string]any{
		"template": "esphome-native", "host": "ESPHome-Meter.local", "encryptionKey": key,
	}, config.WithProperties(config.Properties{Type: "template"}))
	require.NoError(t, err)

	q := url.Values{
		"host": {"esphome-meter.local"}, "port": {"6053"}, "key": {config.MaskedValue},
		"deviceId": {strconv.Itoa(saved.ID)},
	}
	cc, err := discoveryConfig(q)
	require.NoError(t, err)
	require.Equal(t, key, cc.EncryptionKey)

	q.Set("port", "6054")
	_, err = discoveryConfig(q)
	require.ErrorContains(t, err, "new address")

	q.Set("port", "6053")
	q.Set("host", "other.local")
	_, err = discoveryConfig(q)
	require.ErrorContains(t, err, "new address")

	q.Set("deviceId", "0")
	_, err = discoveryConfig(q)
	require.ErrorContains(t, err, "enter the ESPHome API encryption key")

	newKey := base64.StdEncoding.EncodeToString([]byte("12345678901234567890123456789012"))
	q.Set("key", newKey)
	cc, err = discoveryConfig(q)
	require.NoError(t, err)
	require.Equal(t, newKey, cc.EncryptionKey)

	q.Del("key")
	cc, err = discoveryConfig(q)
	require.NoError(t, err)
	require.Empty(t, cc.EncryptionKey)
}
