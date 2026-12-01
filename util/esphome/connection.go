package esphome

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	pb "github.com/mycontroller-org/esphome_api/pkg/api"
)

// Config contains ESPHome Native API connection parameters.
type Config struct {
	Host          string
	Port          int
	EncryptionKey string
	Timeout       time.Duration
}

func (c Config) normalized() (Config, error) {
	c.Host = strings.ToLower(strings.TrimSpace(c.Host))
	if c.Host == "" {
		return c, errors.New("missing ESPHome host")
	}
	if c.Port == 0 {
		c.Port = 6053
	}
	if c.Port < 1 || c.Port > 65535 {
		return c, errors.New("invalid ESPHome port")
	}
	if c.Timeout == 0 {
		c.Timeout = 30 * time.Second
	}
	if c.Timeout < 0 {
		return c, errors.New("ESPHome timeout must be positive")
	}
	if c.EncryptionKey != "" {
		key, err := base64.StdEncoding.DecodeString(c.EncryptionKey)
		if err != nil || len(key) != 32 {
			return c, errors.New("encryption key must be base64 encoded 32 bytes")
		}
	}
	return c, nil
}

type identity struct{ key, device uint32 }

// Sensor describes a numeric ESPHome entity and its latest sample.
type Sensor struct {
	ID, Name, Unit, DeviceClass string
	Value                       float64
	Updated                     time.Time
	Valid                       bool
}

// Connection holds one shared subscription and its sensor cache.
type Connection struct {
	mu      sync.RWMutex
	sensors map[identity]Sensor
	ready   bool
	err     error
	changed chan struct{}
}

type shared struct {
	conn   *Connection
	refs   int
	cancel context.CancelFunc
}

var pool = struct {
	sync.Mutex
	entries map[string]*shared
}{entries: make(map[string]*shared)}

// Acquire shares a connection until the returned release function is called.
func Acquire(ctx context.Context, config Config) (*Connection, func(), error) {
	cc, err := config.normalized()
	if err != nil {
		return nil, nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, nil, err
	}
	address := net.JoinHostPort(cc.Host, strconv.Itoa(cc.Port))
	key := address + "\x00" + cc.EncryptionKey
	pool.Lock()
	s := pool.entries[key]
	if s == nil {
		runCtx, cancel := context.WithCancel(context.Background())
		s = &shared{conn: &Connection{sensors: make(map[identity]Sensor), changed: make(chan struct{})}, cancel: cancel}
		pool.entries[key] = s
		go s.conn.run(runCtx, address, cc.EncryptionKey)
	}
	s.refs++
	pool.Unlock()
	var once sync.Once
	release := func() {
		once.Do(func() {
			pool.Lock()
			defer pool.Unlock()
			s.refs--
			if s.refs == 0 {
				delete(pool.entries, key)
				s.cancel()
			}
		})
	}
	stop := context.AfterFunc(ctx, release)
	return s.conn, func() { stop(); release() }, nil
}

func (c *Connection) signal() { close(c.changed); c.changed = make(chan struct{}) }

func (c *Connection) run(ctx context.Context, address, key string) {
	delay := time.Second
	for ctx.Err() == nil {
		err := c.session(ctx, address, key)
		c.mu.Lock()
		if c.ready {
			delay = time.Second
		}
		c.ready = false
		c.err = err
		c.sensors = make(map[identity]Sensor)
		c.signal()
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(30*time.Second, delay*2)
	}
}

func sensorID(m *pb.ListEntitiesSensorResponse) string {
	// Modern ESPHome firmware omits the legacy object ID.
	id := m.ObjectId
	if id == "" {
		id = m.Name
	}
	if id == "" {
		id = fmt.Sprintf("key:%08x", m.Key)
	}
	if m.DeviceId != 0 {
		id = fmt.Sprintf("%d/%s", m.DeviceId, id)
	}
	return id
}

func (c *Connection) session(ctx context.Context, address, key string) error {
	t, err := dial(ctx, address, key, 5*time.Second)
	if err != nil {
		return err
	}
	defer t.Close()
	stop := context.AfterFunc(ctx, func() { _ = t.Close() })
	defer stop()
	heartbeatCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeatCtx.Done():
				return
			case <-ticker.C:
				if err := t.send(&pb.PingRequest{}); err != nil {
					_ = t.Close()
					return
				}
			}
		}
	}()
	if err = t.send(&pb.ListEntitiesRequest{}); err != nil {
		return err
	}
	if err = t.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	for {
		msg, err := t.receive()
		if err != nil {
			return err
		}
		switch m := msg.(type) {
		case *pb.ListEntitiesSensorResponse:
			c.mu.Lock()
			c.sensors[identity{m.Key, m.DeviceId}] = Sensor{ID: sensorID(m), Name: m.Name, Unit: m.UnitOfMeasurement, DeviceClass: m.DeviceClass}
			c.mu.Unlock()
		case *pb.ListEntitiesDoneResponse:
			if err = t.send(&pb.SubscribeStatesRequest{}); err != nil {
				return err
			}
			c.mu.Lock()
			c.ready = true
			c.err = nil
			c.signal()
			c.mu.Unlock()
		case *pb.SensorStateResponse:
			c.mu.Lock()
			id := identity{m.Key, m.DeviceId}
			if sensor, ok := c.sensors[id]; ok {
				sensor.Value = float64(m.State)
				sensor.Updated = time.Now()
				sensor.Valid = !m.MissingState && !math.IsNaN(sensor.Value) && !math.IsInf(sensor.Value, 0)
				c.sensors[id] = sensor
				c.signal()
			}
			c.mu.Unlock()
		case *pb.PingRequest:
			if err = t.send(&pb.PingResponse{}); err != nil {
				return err
			}
		case *pb.DisconnectRequest:
			_ = t.send(&pb.DisconnectResponse{})
			return errors.New("ESPHome disconnected")
		case *pb.GetTimeRequest:
			if err = t.send(&pb.GetTimeResponse{EpochSeconds: uint32(time.Now().Unix())}); err != nil {
				return err
			}
		}
		// A bounded read also detects silent peers without concurrent protocol writes.
		c.mu.RLock()
		ready := c.ready
		c.mu.RUnlock()
		if ready {
			if err = t.SetReadDeadline(time.Now().Add(45 * time.Second)); err != nil {
				return err
			}
		}
	}
}

// Sensors waits for complete discovery and returns a cache snapshot.
func (c *Connection) Sensors(ctx context.Context) ([]Sensor, error) {
	for {
		c.mu.RLock()
		ready, err, changed := c.ready, c.err, c.changed
		sensors := make([]Sensor, 0, len(c.sensors))
		if ready {
			for _, s := range c.sensors {
				sensors = append(sensors, s)
			}
		}
		c.mu.RUnlock()
		if ready {
			return sensors, nil
		}
		if err != nil {
			return nil, fmt.Errorf("ESPHome connection: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-changed:
		}
	}
}

// Factor converts a sensor unit to the requested evcc unit.
func Factor(unit, target string) (float64, error) {
	units := map[string]map[string]float64{
		"W":   {"W": 1, "kW": 1000, "MW": 1e6},
		"kWh": {"Wh": .001, "kWh": 1, "MWh": 1000},
		"A":   {"mA": .001, "A": 1},
		"V":   {"mV": .001, "V": 1, "kV": 1000},
		"%":   {"%": 1},
	}
	if target == "" {
		return 1, nil
	}
	if factor, ok := units[target][strings.TrimSpace(unit)]; ok {
		return factor, nil
	}
	return 0, fmt.Errorf("cannot convert unit %q to %q", unit, target)
}

// Value returns a fresh, valid sample in the requested unit.
func (c *Connection) Value(id, unit string, timeout time.Duration, invert bool) (float64, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.ready {
		if c.err != nil {
			return 0, fmt.Errorf("ESPHome connection: %w", c.err)
		}
		return 0, errors.New("ESPHome not connected or discovery incomplete")
	}
	var found *Sensor
	for _, s := range c.sensors {
		if s.ID == id {
			if found != nil {
				return 0, fmt.Errorf("ambiguous ESPHome sensor %q", id)
			}
			copy := s
			found = &copy
		}
	}
	if found == nil {
		return 0, fmt.Errorf("unknown ESPHome sensor %q", id)
	}
	if !found.Valid {
		return 0, fmt.Errorf("ESPHome sensor %q unavailable", id)
	}
	if age := time.Since(found.Updated); age > timeout {
		return 0, fmt.Errorf("ESPHome sensor %q stale (last update %s ago, timeout %s)", id, age.Round(time.Second), timeout)
	}
	factor, err := Factor(found.Unit, unit)
	if err != nil {
		return 0, err
	}
	value := found.Value * factor
	if invert {
		value = -value
	}
	return value, nil
}

// Read waits for discovery and the first sample, then enforces sample freshness.
func (c *Connection) Read(ctx context.Context, id, unit string, timeout time.Duration, invert bool) (float64, error) {
	for {
		c.mu.RLock()
		wait := !c.ready && c.err == nil
		if c.ready {
			for _, s := range c.sensors {
				if s.ID == id && s.Updated.IsZero() {
					wait = true
				}
			}
		}
		changed := c.changed
		c.mu.RUnlock()
		if !wait {
			return c.Value(id, unit, timeout, invert)
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-changed:
		}
	}
}
