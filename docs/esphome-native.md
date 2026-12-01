# ESPHome Native API

The `esphome` numeric plugin reads sensors directly from the ESPHome Native API.
The `esphome-native` meter template maps those sensors to evcc readings.

## Local build

Run `npm ci`, `PATH="$PWD/node_modules/.bin:$PATH" make ui build` with Go 1.27+
and Node available. Run `go test -race ./util/esphome ./plugin ./meter ./util/templates`
and `PATH="$PWD/node_modules/.bin:$PATH" playwright test tests/config-esphome.spec.ts --workers=1`.
The browser test checks the twelve selectors using service fixtures. The Go
integration tests use TCP device simulators, including Noise encryption.

## Test with an ESPHome device

1. Enable `api:` in the device firmware. Use the key from `api.encryption.key`,
   not the OTA key or Wi-Fi password. No firmware changes are needed when the
   Native API already exposes the required numeric sensors.
2. Start an isolated local instance, preserving the production database and
   configuration: `./evcc --config /path/to/test.yaml --database /tmp/evcc-esphome-test.db --disable-auth --disable-onboarding`.
   Use a local test configuration and bind the test web server to `127.0.0.1`
   on an unused port. Do not run two controllers against the same charger.
3. In configuration, add an ESPHome Native API meter, enter the device hostname
   or IP, port (6053 by default) and API encryption key. The key may be empty
   only for devices configured with an unencrypted API. When reopening a saved
   meter with the same host and port, discovery reuses the stored key server-side.
4. Select the signed net active power sensor. Suggestions show object IDs,
   friendly names and units, with live values when already received. IDs come
   from Native API discovery. Firmware that omits the legacy object ID uses
   the exact sensor name, or the protocol key if the name is empty. Subdevice
   IDs are prefixed with `<device_id>/`.
5. Select cumulative import/export energy if available. Expand advanced settings
   for phase currents, phase powers and voltages. Leave an entire phase group
   empty or select all three phases. The net power sensor is required.
6. Validate the meter. With a known household load, grid import must be positive.
   When exporting, it must be negative. Enable `invert` if the device uses the
   opposite convention. This reverses total and phase power, not energy counters.
7. Compare readings against the meter display and Home Assistant. Confirm W,
   kWh, A and V conversions. Energy sensors should be lifetime cumulative values,
   not daily reset counters.
8. Restart or disconnect the ESPHome device. Reads must return an error rather than cached
   success. After reconnection, discovery and values must recover automatically.
9. Stop sensor updates while leaving the API online. Power and phase readings
   become stale after `timeout` (30s by default). Cumulative energy uses a separate
   `energytimeout` (2m by default). Set it above the reporting interval of the
   energy sensors.
10. Test an incorrect PSK and an unavailable host. Neither may return successful
    cached readings. Restore the correct configuration and validate again.

Example mapping (replace every sensor ID with an actual discovery result):

```yaml
meters:
  - name: grid
    type: template
    template: esphome-native
    usage: grid
    host: esphome-meter.local
    port: 6053
    encryptionKey: "YOUR_BASE64_API_KEY"
    timeout: 30s
    energytimeout: 2m
    invert: false
    power: net_power
    energy: import_energy
    returnEnergy: export_energy
    currentL1: current_l1
    currentL2: current_l2
    currentL3: current_l3
    powerL1: power_l1
    powerL2: power_l2
    powerL3: power_l3
    voltageL1: voltage_l1
    voltageL2: voltage_l2
    voltageL3: voltage_l3

site:
  meters:
    grid: grid
```

If the ESPHome device exposes separate positive import and export power, create a
signed net-power sensor in ESPHome first (`import - export`). This version maps
one sensor to each reading and does not perform sensor arithmetic.

The same plugin can be used directly in custom PV, battery and charge meters:

```yaml
power:
  source: esphome
  host: esphome.local
  encryptionkey: "YOUR_BASE64_API_KEY"
  sensor: inverter_power
  unit: W
  timeout: 30s
  invert: false
```

Supported conversions: W/kW/MW to W, Wh/kWh/MWh to kWh, mA/A to A,
mV/V/kV to V, and percent to percent. An omitted plugin `unit` returns the raw
numeric value. Unknown units, missing states, NaN, infinity, stale samples and
unknown/ambiguous IDs return errors. Battery control and SoC UI are outside the
first version; custom meters can reuse the numeric plugin for SoC.

## Implementation and protocol validation

- One subscription is shared by normalized host, port and PSK, independently of
  each reader's freshness timeout. Context cancellation releases readers and
  closes the connection when the last reader leaves.
- Connection/handshake/discovery timeout: 5s; first-reading wait: at most 5s;
  GUI discovery deadline: 8s. Heartbeat: 20s; idle read deadline: 45s.
- Reconnect backoff: 1s, 2s, 4s, up to 30s. A successful subscription resets the
  delay. Every disconnect clears samples and entity keys. Every new session
  rediscovers before subscribing.
- `github.com/mycontroller-org/esphome_api v1.4.0` supplies generated protobuf
  types and message ID mappings. Its schema tracks ESPHome 2026.7.0. The relevant
  sensor messages were compared with ESPHome 2026.11.0 and retain the same IDs,
  field numbers and types, including subdevice IDs.
- The upstream high-level client is not used: its handshake reads are not
  deadline bounded and its cipher state mutation is outside its write lock.
  The local transport owns the socket and serializes encryption plus writes.
- Noise NNpsk0 uses X25519, ChaCha20-Poly1305 and SHA256 through
  `github.com/flynn/noise v1.1.0`. A configured PSK never falls back to plaintext.
  Legacy API password authentication is not supported in this version.
- Dynamic suggestions use the existing `service.Option` and combobox mechanism,
  filtering by supported unit. Service responses are not cached by HTTP.

Sources:
- https://github.com/mycontroller-org/esphome_api/tree/v1.4.0
- https://github.com/flynn/noise/tree/v1.1.0
- https://developers.esphome.io/architecture/api/protocol_details/
- https://github.com/esphome/esphome/blob/2026.11.0/esphome/components/api/api.proto
