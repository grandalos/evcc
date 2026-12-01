package esphome

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/evcc-io/evcc/server/service"
	"github.com/evcc-io/evcc/util/config"
	"github.com/evcc-io/evcc/util/templates"
	"github.com/spf13/cast"
)

func init() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /entities", getEntities)
	service.Register("esphome", mux)
}

func getEntities(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	fail := func(err error) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
	}
	q := r.URL.Query()
	cc, err := discoveryConfig(q)
	if err != nil {
		fail(err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	conn, release, err := Acquire(ctx, cc)
	if err != nil {
		fail(err)
		return
	}
	defer release()
	sensors, err := conn.Sensors(ctx)
	if err != nil {
		fail(err)
		return
	}
	options := make([]service.Option, 0, len(sensors))
	for _, s := range sensors {
		_, err := Factor(s.Unit, q.Get("unit"))
		if err != nil {
			continue
		}
		hint := s.Unit
		if s.Valid && time.Since(s.Updated) <= 30*time.Second {
			hint = fmt.Sprintf("%g %s", s.Value, s.Unit)
		}
		options = append(options, service.Option{Value: s.ID, Label: s.Name, Hint: hint, Match: true})
	}
	slices.SortFunc(options, func(a, b service.Option) int { return cmp.Compare(a.Value, b.Value) })
	_ = json.NewEncoder(w).Encode(options)
}

// discoveryConfig resolves the masked key only for the saved endpoint.
func discoveryConfig(q url.Values) (Config, error) {
	cc := Config{Host: q.Get("host"), EncryptionKey: q.Get("key")}
	if port := q.Get("port"); port != "" {
		var err error
		cc.Port, err = strconv.Atoi(port)
		if err != nil {
			return Config{}, errors.New("invalid ESPHome port")
		}
	}
	if cc.EncryptionKey != config.MaskedValue {
		return cc.normalized()
	}
	cc.EncryptionKey = ""
	cc, err := cc.normalized()
	if err != nil {
		return Config{}, err
	}

	id, err := strconv.Atoi(q.Get("deviceId"))
	if err != nil || id <= 0 {
		return Config{}, errors.New("enter the ESPHome API encryption key")
	}
	saved, err := config.ConfigByID(id)
	if err != nil || saved.Class != templates.Meter || saved.Type != "template" ||
		saved.Data["template"] != "esphome-native" {
		return Config{}, errors.New("no saved ESPHome meter for sensor discovery")
	}

	// Match by configured endpoint so a changed address cannot use the stored key.
	storedPort := cast.ToInt(saved.Data["port"])
	if storedPort == 0 {
		storedPort = 6053
	}
	if !strings.EqualFold(strings.TrimSpace(cast.ToString(saved.Data["host"])), cc.Host) || storedPort != cc.Port {
		return Config{}, errors.New("enter the ESPHome API encryption key for the new address")
	}
	cc.EncryptionKey = cast.ToString(saved.Data["encryptionKey"])
	return cc.normalized()
}
