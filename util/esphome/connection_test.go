package esphome

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"io"
	"math"
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/flynn/noise"
	pb "github.com/mycontroller-org/esphome_api/pkg/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnitsAndSamples(t *testing.T) {
	for _, tc := range []struct {
		from, to string
		factor   float64
	}{
		{"kW", "W", 1000}, {"W", "W", 1}, {"Wh", "kWh", .001}, {"MWh", "kWh", 1000}, {"mA", "A", .001}, {"kV", "V", 1000},
	} {
		t.Run(tc.from+tc.to, func(t *testing.T) {
			f, err := Factor(tc.from, tc.to)
			require.NoError(t, err)
			assert.Equal(t, tc.factor, f)
		})
	}
	_, err := Factor("W", "A")
	require.Error(t, err)
	c := &Connection{ready: true, sensors: map[identity]Sensor{{1, 0}: {ID: "power", Unit: "kW", Value: 2, Valid: true, Updated: time.Now()}}}
	value, err := c.Value("power", "W", time.Minute, true)
	require.NoError(t, err)
	assert.Equal(t, -2000., value)
	_, err = c.Value("missing", "W", time.Minute, false)
	require.ErrorContains(t, err, "unknown")
	_, err = c.Value("power", "W", time.Nanosecond, false)
	require.ErrorContains(t, err, "stale")
	c.sensors[identity{1, 0}] = Sensor{ID: "power", Unit: "W", Value: math.NaN(), Valid: false, Updated: time.Now()}
	_, err = c.Value("power", "W", time.Minute, false)
	require.ErrorContains(t, err, "unavailable")
	c.ready = false
	_, err = c.Value("power", "W", time.Minute, false)
	require.ErrorContains(t, err, "not connected")
}

func TestSensorID(t *testing.T) {
	for _, tc := range []struct {
		entity *pb.ListEntitiesSensorResponse
		want   string
	}{
		{&pb.ListEntitiesSensorResponse{ObjectId: "net_power", Name: "Net Power"}, "net_power"},
		{&pb.ListEntitiesSensorResponse{Name: "Net Power"}, "Net Power"},
		{&pb.ListEntitiesSensorResponse{Name: "Net Power", DeviceId: 7}, "7/Net Power"},
		{&pb.ListEntitiesSensorResponse{Key: 42}, "key:0000002a"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			assert.Equal(t, tc.want, sensorID(tc.entity))
		})
	}
}

func TestConfigValidation(t *testing.T) {
	for _, cc := range []Config{{}, {Host: "x", Port: -1}, {Host: "x", Port: 65536}, {Host: "x", Timeout: -1}, {Host: "x", EncryptionKey: "bad"}} {
		_, _, err := Acquire(context.Background(), cc)
		require.Error(t, err)
	}
	cc, err := (Config{Host: " ESPHOME.LOCAL "}).normalized()
	require.NoError(t, err)
	assert.Equal(t, "esphome.local", cc.Host)
	assert.Equal(t, 6053, cc.Port)
}

func serveNode(conn net.Conn, key string, states bool) error {
	defer conn.Close()
	t := &transport{Conn: conn, reader: bufio.NewReader(conn), timeout: time.Second}
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if key != "" {
		if _, err := t.readFrame(); err != nil {
			return err
		}
		if err := t.writeFrame([]byte{1, 't', 'e', 's', 't', 0}); err != nil {
			return err
		}
		psk, _ := base64.StdEncoding.DecodeString(key)
		hs, err := noise.NewHandshakeState(noise.Config{Pattern: noise.HandshakeNN, CipherSuite: noise.NewCipherSuite(noise.DH25519, noise.CipherChaChaPoly, noise.HashSHA256), Prologue: []byte("NoiseAPIInit\x00\x00"), PresharedKey: psk, PresharedKeyPlacement: 0})
		if err != nil {
			return err
		}
		msg, err := t.readFrame()
		if err != nil {
			return err
		}
		if _, _, _, err = hs.ReadMessage(nil, msg[1:]); err != nil {
			return err
		}
		msg, tx, rx, err := hs.WriteMessage(nil, nil)
		if err != nil {
			return err
		}
		if err = t.writeFrame(append([]byte{0}, msg...)); err != nil {
			return err
		}
		t.rx = tx
		t.tx = rx
	}
	for {
		msg, err := t.receive()
		if err != nil {
			return err
		}
		switch msg.(type) {
		case *pb.HelloRequest:
			err = t.send(&pb.HelloResponse{ApiVersionMajor: 1, ApiVersionMinor: 14})
		case *pb.ListEntitiesRequest:
			err = t.send(&pb.ListEntitiesSensorResponse{Key: 1, Name: "Net Power", UnitOfMeasurement: "kW", DeviceClass: "power"})
			if err == nil {
				err = t.send(&pb.ListEntitiesDoneResponse{})
			}
		case *pb.SubscribeStatesRequest:
			if states {
				err = t.send(&pb.SensorStateResponse{Key: 1, State: 1.25})
			}
		case *pb.PingRequest:
			err = t.send(&pb.PingResponse{})
		}
		if err != nil {
			return err
		}
	}
}

func startNode(t *testing.T, key string) (Config, *atomic.Int32) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	count := &atomic.Int32{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			count.Add(1)
			go func() {
				stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
				defer stop()
				_ = serveNode(conn, key, true)
			}()
		}
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	return Config{Host: "127.0.0.1", Port: port, EncryptionKey: key}, count
}

func TestSharedSubscription(t *testing.T) {
	for _, key := range []string{"", base64.StdEncoding.EncodeToString(make([]byte, 32))} {
		t.Run(key, func(t *testing.T) {
			config, count := startNode(t, key)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			a, release, err := Acquire(ctx, config)
			require.NoError(t, err)
			defer release()
			b, releaseB, err := Acquire(ctx, config)
			require.NoError(t, err)
			defer releaseB()
			require.Same(t, a, b)
			sensors, err := a.Sensors(ctx)
			require.NoError(t, err)
			require.Len(t, sensors, 1)
			assert.Equal(t, "Net Power", sensors[0].ID)
			require.Eventually(t, func() bool { v, e := a.Value("Net Power", "W", time.Minute, false); return e == nil && v == 1250 }, time.Second, 5*time.Millisecond)
			assert.EqualValues(t, 1, count.Load())
			release()
			require.Eventually(t, func() bool { _, e := b.Value("Net Power", "W", time.Minute, false); return e == nil }, time.Second, time.Millisecond)
		})
	}
}

func TestHandshakeDeadlineAndWrongKey(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()
	go func() {
		conn, e := listener.Accept()
		if e == nil {
			defer conn.Close()
			_, _ = io.Copy(io.Discard, conn)
		}
	}()
	started := time.Now()
	_, err = dial(context.Background(), listener.Addr().String(), base64.StdEncoding.EncodeToString(make([]byte, 32)), 50*time.Millisecond)
	require.Error(t, err)
	assert.Less(t, time.Since(started), time.Second)
	config, _ := startNode(t, base64.StdEncoding.EncodeToString(make([]byte, 32)))
	_, err = dial(context.Background(), net.JoinHostPort(config.Host, fmtPort(config.Port)), base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", 32))), time.Second)
	require.Error(t, err)
}

func fmtPort(port int) string { return strconv.Itoa(port) }

func TestMalformedPlaintext(t *testing.T) {
	for _, data := range [][]byte{{1, 0, 0}, append([]byte{0}, binary.AppendUvarint(nil, 65536)...)} {
		a, b := net.Pipe()
		go func() { _, _ = b.Write(data); _ = b.Close() }()
		tr := &transport{Conn: a, reader: bufio.NewReader(a)}
		_, err := tr.receive()
		require.Error(t, err)
		_ = a.Close()
	}
}

func TestEntityService(t *testing.T) {
	config, _ := startNode(t, "")
	r := httptest.NewRequest("GET", "/entities?host=127.0.0.1&port="+fmtPort(config.Port)+"&unit=W", nil)
	w := httptest.NewRecorder()
	getEntities(w, r)
	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "Net Power")
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	w = httptest.NewRecorder()
	getEntities(w, httptest.NewRequest("GET", "/entities?host=x&port=bad", nil))
	assert.Equal(t, 400, w.Code)
}

func TestReconnectClearsOldKeys(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	disconnect := make(chan struct{})
	var sessions atomic.Int32
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			session := sessions.Add(1)
			go func() {
				defer conn.Close()
				stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
				defer stop()
				tr := &transport{Conn: conn, reader: bufio.NewReader(conn), timeout: time.Second}
				key := uint32(session)
				for {
					msg, err := tr.receive()
					if err != nil {
						return
					}
					switch msg.(type) {
					case *pb.HelloRequest:
						_ = tr.send(&pb.HelloResponse{ApiVersionMajor: 1})
					case *pb.ListEntitiesRequest:
						_ = tr.send(&pb.ListEntitiesSensorResponse{Key: key, ObjectId: "power", UnitOfMeasurement: "W"})
						_ = tr.send(&pb.ListEntitiesDoneResponse{})
					case *pb.SubscribeStatesRequest:
						_ = tr.send(&pb.SensorStateResponse{Key: key, State: float32(session * 100)})
						if session == 1 {
							select {
							case <-disconnect:
								return
							case <-ctx.Done():
								return
							}
						}
					case *pb.PingRequest:
						_ = tr.send(&pb.PingResponse{})
					}
				}
			}()
		}
	}()
	c, release, err := Acquire(ctx, Config{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port})
	require.NoError(t, err)
	defer release()
	value, err := c.Read(ctx, "power", "W", time.Minute, false)
	require.NoError(t, err)
	require.Equal(t, 100., value)
	close(disconnect)
	require.Eventually(t, func() bool { _, e := c.Value("power", "W", time.Minute, false); return e != nil }, time.Second, 5*time.Millisecond)
	require.Eventually(t, func() bool { v, e := c.Value("power", "W", time.Minute, false); return e == nil && v == 200 }, 5*time.Second, 5*time.Millisecond)
	c.mu.RLock()
	assert.Len(t, c.sensors, 1)
	c.mu.RUnlock()
}

func TestMissingAndInvalidState(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	c := &Connection{ready: true, changed: make(chan struct{}), sensors: map[identity]Sensor{{1, 0}: {ID: "power", Unit: "W"}}}
	_, err := c.Read(ctx, "power", "W", time.Second, false)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	for _, value := range []float64{math.NaN(), math.Inf(1), 0} {
		c.sensors[identity{1, 0}] = Sensor{ID: "power", Unit: "W", Value: value, Updated: time.Now(), Valid: false}
		_, err := c.Read(t.Context(), "power", "W", time.Second, false)
		require.ErrorContains(t, err, "unavailable")
	}
}
