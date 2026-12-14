package faloop

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ssoe/HoneyHunts/internal/engine"
)

const (
	eioRecordSeparator = "\x1e"
	sioLegacyEventPref = "42/legacy,"
)

// EngineIOOpen is decoded from the initial '0{...}' Engine.IO v4 handshake packet.
type EngineIOOpen struct {
	SID          string   `json:"sid"`
	Upgrades     []string `json:"upgrades"`
	PingInterval int      `json:"pingInterval"` // milliseconds
	PingTimeout  int      `json:"pingTimeout"`  // milliseconds
	MaxPayload   int      `json:"maxPayload"`
}

// DCWindowEntry is a single normalized S-rank timer from GET /api/app/data-center/<dc>?region=true.
type DCWindowEntry struct {
	WorldID       uint16
	MobID         uint32
	InstanceID    uint8
	StartedAt     time.Time
	PrevStartedAt *time.Time
}

// SplitEngineIOPackets splits a batched Engine.IO v4 HTTP long-polling body on ASCII 0x1e.
func SplitEngineIOPackets(body string) []string {
	if body == "" {
		return nil
	}
	raw := strings.Split(body, eioRecordSeparator)
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ParseEngineIOOpen decodes an Engine.IO v4 open packet ('0{...}').
func ParseEngineIOOpen(packet string) (EngineIOOpen, error) {
	if !strings.HasPrefix(packet, "0{") {
		return EngineIOOpen{}, fmt.Errorf("unexpected Engine.IO open packet: %q", truncateForErr(packet, 80))
	}
	var open EngineIOOpen
	if err := json.Unmarshal([]byte(packet[1:]), &open); err != nil {
		return EngineIOOpen{}, fmt.Errorf("parse Engine.IO open json: %w", err)
	}
	if open.SID == "" {
		return EngineIOOpen{}, fmt.Errorf("Engine.IO open packet missing sid")
	}
	return open, nil
}

// ParseLegacyMessage decodes a Socket.IO v4 '42/legacy,["message", {...}]' packet into a normalized
// engine.FaloopEvent. Returns (event, true, nil) for actionable S-rank death, death_undo, or
// mobworldkill:recentAdd events; returns (_, false, nil) for non-S-rank, snipe, or irrelevant packets.
func ParseLegacyMessage(packet string, lookup *Lookup, now time.Time) (engine.FaloopEvent, bool, error) {
	if !strings.HasPrefix(packet, sioLegacyEventPref) {
		return engine.FaloopEvent{}, false, nil
	}
	payloadStr := packet[len(sioLegacyEventPref):]

	var arr []json.RawMessage
	if err := json.Unmarshal([]byte(payloadStr), &arr); err != nil {
		return engine.FaloopEvent{}, false, fmt.Errorf("parse socketio event array: %w", err)
	}
	if len(arr) < 2 {
		return engine.FaloopEvent{}, false, nil
	}

	var eventName string
	if err := json.Unmarshal(arr[0], &eventName); err != nil {
		return engine.FaloopEvent{}, false, fmt.Errorf("parse socketio event name: %w", err)
	}
	if eventName != "message" {
		return engine.FaloopEvent{}, false, nil
	}

	var env struct {
		Type    string          `json:"type"`
		SubType string          `json:"subType"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(arr[1], &env); err != nil {
		return engine.FaloopEvent{}, false, fmt.Errorf("parse faloop message envelope: %w", err)
	}

	switch {
	case env.Type == "mob" && env.SubType == "report":
		return parseMobReport(env.Data, lookup, now)
	case env.Type == "mobworldkill" && env.SubType == "recentAdd":
		return parseMobWorldKillRecentAdd(env.Data, lookup, now)
	default:
		return engine.FaloopEvent{}, false, nil
	}
}

func parseMobReport(raw json.RawMessage, lookup *Lookup, now time.Time) (engine.FaloopEvent, bool, error) {
	var body struct {
		Action string `json:"action"`
		ID     struct {
			MobID        string `json:"mobId"`
			WorldID      string `json:"worldId"`
			ZoneInstance *int   `json:"zoneInstance"`
		} `json:"id"`
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return engine.FaloopEvent{}, false, fmt.Errorf("parse mob report: %w", err)
	}
	if body.Action != "death" && body.Action != "death_undo" {
		return engine.FaloopEvent{}, false, nil
	}

	mob, ok := lookup.Mob(body.ID.MobID)
	if !ok {
		return engine.FaloopEvent{}, false, nil
	}
	world, ok := lookup.World(body.ID.WorldID)
	if !ok {
		return engine.FaloopEvent{}, false, nil
	}

	// Window index filter: ignore if present and != 1.
	if rawNum, exists := body.Data["num"]; exists && !isJSONNull(rawNum) {
		var num int
		if err := json.Unmarshal(rawNum, &num); err == nil && num != 1 {
			return engine.FaloopEvent{}, false, nil
		}
	}

	// CRITICAL snipe filter: ignore snipe reports and snipe undos.
	if rawSnipe, exists := body.Data["snipedNum"]; exists && !isJSONNull(rawSnipe) {
		return engine.FaloopEvent{}, false, nil
	}

	var instID uint8
	if body.ID.ZoneInstance != nil && *body.ID.ZoneInstance > 0 {
		instID = uint8(*body.ID.ZoneInstance)
	}

	hasStartedAt := false
	var startedAt *time.Time
	if rawStarted, exists := body.Data["startedAt"]; exists {
		hasStartedAt = true
		if !isJSONNull(rawStarted) {
			t, err := parseISOString(rawStarted)
			if err != nil {
				return engine.FaloopEvent{}, false, fmt.Errorf("parse startedAt: %w", err)
			}
			startedAt = &t
		}
	}

	var prevStartedAt *time.Time
	if rawPrev, exists := body.Data["prevStartedAt"]; exists && !isJSONNull(rawPrev) {
		if t, err := parseISOString(rawPrev); err == nil {
			prevStartedAt = &t
		}
	}

	if body.Action == "death" {
		if startedAt == nil {
			return engine.FaloopEvent{}, false, nil
		}
		return engine.FaloopEvent{
			Kind:          "death",
			WorldID:       world.WorldID,
			MobID:         mob.MobID,
			InstanceID:    instID,
			HasStartedAt:  true,
			StartedAt:     startedAt,
			PrevStartedAt: prevStartedAt,
			ReceivedAt:    now.UTC(),
		}, true, nil
	}

	return engine.FaloopEvent{
		Kind:          "death_undo",
		WorldID:       world.WorldID,
		MobID:         mob.MobID,
		InstanceID:    instID,
		HasStartedAt:  hasStartedAt,
		StartedAt:     startedAt,
		PrevStartedAt: prevStartedAt,
		ReceivedAt:    now.UTC(),
	}, true, nil
}

func parseMobWorldKillRecentAdd(raw json.RawMessage, lookup *Lookup, now time.Time) (engine.FaloopEvent, bool, error) {
	var body struct {
		MobID2       string  `json:"mobId2"`
		WorldID2     string  `json:"worldId2"`
		ZoneInstance *int    `json:"zoneInstance"`
		SpawnedAt    *string `json:"spawnedAt"`
		KilledAt     *string `json:"killedAt"`
		IsFailed     bool    `json:"isFailed"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return engine.FaloopEvent{}, false, fmt.Errorf("parse mobworldkill recentAdd: %w", err)
	}
	if body.IsFailed || body.SpawnedAt == nil || *body.SpawnedAt == "" || body.KilledAt == nil || *body.KilledAt == "" {
		return engine.FaloopEvent{}, false, nil
	}

	mob, ok := lookup.Mob(body.MobID2)
	if !ok {
		return engine.FaloopEvent{}, false, nil
	}
	world, ok := lookup.World(body.WorldID2)
	if !ok {
		return engine.FaloopEvent{}, false, nil
	}

	killedAt, err := time.Parse(time.RFC3339Nano, *body.KilledAt)
	if err != nil {
		return engine.FaloopEvent{}, false, fmt.Errorf("parse recentAdd killedAt: %w", err)
	}
	spawnedAt, err := time.Parse(time.RFC3339Nano, *body.SpawnedAt)
	if err != nil {
		return engine.FaloopEvent{}, false, fmt.Errorf("parse recentAdd spawnedAt: %w", err)
	}
	kUTC := killedAt.UTC()
	sUTC := spawnedAt.UTC()

	var instID uint8
	if body.ZoneInstance != nil && *body.ZoneInstance > 0 {
		instID = uint8(*body.ZoneInstance)
	}

	return engine.FaloopEvent{
		Kind:         "recent_add",
		WorldID:      world.WorldID,
		MobID:        mob.MobID,
		InstanceID:   instID,
		HasStartedAt: true,
		StartedAt:    &kUTC,
		SpawnedAt:    &sUTC,
		ReceivedAt:   now.UTC(),
	}, true, nil
}

// ParseDCWindows decodes GET /api/app/data-center/<dc>?region=true into Rank S window timers.
func ParseDCWindows(body []byte, lookup *Lookup) ([]DCWindowEntry, error) {
	var resp struct {
		Success *bool `json:"success"`
		Data    struct {
			Status struct {
				Windows []struct {
					Num           *int    `json:"num"`
					StartedAt     *string `json:"startedAt"`
					PrevStartedAt *string `json:"prevStartedAt"`
					MobID2        string  `json:"mobId2"`
					WorldID2      string  `json:"worldId2"`
					ZoneInstance  *int    `json:"zoneInstance"`
					SnipedNum     *int    `json:"snipedNum"`
					Failed        bool    `json:"failed"`
				} `json:"windows"`
			} `json:"status"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("parse dc windows json: %w", err)
	}

	entries := make([]DCWindowEntry, 0, len(resp.Data.Status.Windows))
	for _, w := range resp.Data.Status.Windows {
		if w.Num != nil && *w.Num != 0 && *w.Num != 1 {
			continue
		}
		if w.StartedAt == nil || strings.TrimSpace(*w.StartedAt) == "" {
			continue
		}
		mob, ok := lookup.Mob(w.MobID2)
		if !ok {
			continue
		}
		world, ok := lookup.World(w.WorldID2)
		if !ok {
			continue
		}
		startedAt, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(*w.StartedAt))
		if err != nil {
			continue
		}

		var prevAt *time.Time
		if w.PrevStartedAt != nil && strings.TrimSpace(*w.PrevStartedAt) != "" {
			if p, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(*w.PrevStartedAt)); err == nil {
				pUTC := p.UTC()
				prevAt = &pUTC
			}
		}

		var instID uint8
		if w.ZoneInstance != nil && *w.ZoneInstance > 0 {
			instID = uint8(*w.ZoneInstance)
		}

		entries = append(entries, DCWindowEntry{
			WorldID:       world.WorldID,
			MobID:         mob.MobID,
			InstanceID:    instID,
			StartedAt:     startedAt.UTC(),
			PrevStartedAt: prevAt,
		})
	}
	return entries, nil
}

func isJSONNull(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func parseISOString(raw json.RawMessage) (time.Time, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return time.Time{}, err
	}
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(s))
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

func truncateForErr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
