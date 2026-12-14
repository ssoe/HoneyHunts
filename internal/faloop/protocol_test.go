package faloop

import (
	"testing"
	"time"

	"github.com/ssoe/HoneyHunts/internal/seed"
)

func testLookup() *Lookup {
	return NewLookup(&seed.Bundle{
		Worlds: map[uint16]seed.World{
			87:  {WorldID: 87, Name: "Sophia", DCID: 9, Region: "OCE"},
			75:  {WorldID: 75, Name: "Malboro", DCID: 8, Region: "NA"},
			406: {WorldID: 406, Name: "Halicarnassus", DCID: 11, Region: "NA"},
			67:  {WorldID: 67, Name: "Shiva", DCID: 7, Region: "EU"},
		},
		Mobs: map[uint32]seed.HuntMob{
			2954: {MobID: 2954, Name: "Wulgaru", Rank: seed.RankS, TerritoryID: 152},
			2964: {MobID: 2964, Name: "The Garlok", Rank: seed.RankS, TerritoryID: 137},
			2956: {MobID: 2956, Name: "Thousand-cast Theda", Rank: seed.RankS, TerritoryID: 154},
			2959: {MobID: 2959, Name: "Lampalagua", Rank: seed.RankS, TerritoryID: 145},
			2936: {MobID: 2936, Name: "Forneus", Rank: seed.RankA, TerritoryID: 152},
		},
	})
}

func TestSplitEngineIOPacketsAndOpen(t *testing.T) {
	body := `2` + "\x1e" + `40/legacy,{"sid":"abc123"}` + "\x1e" + `42/legacy,["message",{"type":"ping"}]`
	pkts := SplitEngineIOPackets(body)
	if len(pkts) != 3 {
		t.Fatalf("expected 3 batched packets, got %d: %q", len(pkts), pkts)
	}
	if pkts[0] != "2" {
		t.Fatalf("expected ping packet '2', got %q", pkts[0])
	}

	open, err := ParseEngineIOOpen(`0{"sid":"eio-xyz","upgrades":["websocket"],"pingInterval":25000,"pingTimeout":20000,"maxPayload":16384}`)
	if err != nil {
		t.Fatalf("ParseEngineIOOpen failed: %v", err)
	}
	if open.SID != "eio-xyz" || open.PingInterval != 25000 || open.PingTimeout != 20000 {
		t.Fatalf("unexpected open info: %+v", open)
	}
}

func TestParseLegacyMessageRealPayloads(t *testing.T) {
	lookup := testLookup()
	now := time.Date(2026, 12, 13, 15, 0, 0, 0, time.UTC)

	// 1. Live S-rank death (wulgaru on sophia)
	deathPkt := `42/legacy,["message",{"type":"mob","subType":"report","data":{"action":"death","id":{"mobId":"wulgaru","worldId":"sophia"},"data":{"num":1,"startedAt":"2026-12-13T14:59:46.221Z","prevStartedAt":"2026-12-10T04:52:02.780Z"}}}]`
	ev, ok, err := ParseLegacyMessage(deathPkt, lookup, now)
	if err != nil || !ok {
		t.Fatalf("expected valid death event, got ok=%v err=%v", ok, err)
	}
	if ev.Kind != "death" || ev.MobID != 2954 || ev.WorldID != 87 || ev.InstanceID != 0 {
		t.Fatalf("unexpected death event metadata: %+v", ev)
	}
	if ev.StartedAt == nil || ev.StartedAt.Format(time.RFC3339Nano) != "2026-12-13T14:59:46.221Z" {
		t.Fatalf("unexpected StartedAt: %v", ev.StartedAt)
	}
	if ev.PrevStartedAt == nil || ev.PrevStartedAt.Format(time.RFC3339Nano) != "2026-12-10T04:52:02.78Z" {
		t.Fatalf("unexpected PrevStartedAt: %v", ev.PrevStartedAt)
	}

	// 2. Instanced zone death (zoneInstance: 2)
	instPkt := `42/legacy,["message",{"type":"mob","subType":"report","data":{"action":"death","id":{"mobId":"thousand_cast_theda","worldId":"halicarnassus","zoneInstance":2},"data":{"num":1,"startedAt":"2026-12-13T16:34:39.080Z"}}}]`
	ev, ok, err = ParseLegacyMessage(instPkt, lookup, now)
	if err != nil || !ok || ev.InstanceID != 2 || ev.MobID != 2956 || ev.WorldID != 406 {
		t.Fatalf("unexpected instanced event: ev=%+v ok=%v err=%v", ev, ok, err)
	}

	// 3. Snipe rejection (snipedNum present)
	snipePkt := `42/legacy,["message",{"type":"mob","subType":"report","data":{"action":"death","id":{"mobId":"the_garlok","worldId":"malboro"},"data":{"num":1,"snipedNum":3}}}]`
	if _, ok, err := ParseLegacyMessage(snipePkt, lookup, now); err != nil || ok {
		t.Fatalf("expected snipe to be ignored, got ok=%v err=%v", ok, err)
	}

	// 4. Non-S-rank (A-rank forneus) must be ignored
	aRankPkt := `42/legacy,["message",{"type":"mob","subType":"report","data":{"action":"death","id":{"mobId":"forneus","worldId":"sophia"},"data":{"num":1,"startedAt":"2026-12-13T14:59:46.221Z"}}}]`
	if _, ok, err := ParseLegacyMessage(aRankPkt, lookup, now); err != nil || ok {
		t.Fatalf("expected A-rank death to be ignored, got ok=%v err=%v", ok, err)
	}

	// 5a. death_undo with explicit timestamp
	undoTsPkt := `42/legacy,["message",{"type":"mob","subType":"report","data":{"action":"death_undo","id":{"mobId":"wulgaru","worldId":"sophia"},"data":{"num":1,"startedAt":"2026-12-10T04:52:02.780Z"}}}]`
	ev, ok, err = ParseLegacyMessage(undoTsPkt, lookup, now)
	if err != nil || !ok || ev.Kind != "death_undo" || !ev.HasStartedAt || ev.StartedAt == nil {
		t.Fatalf("expected death_undo with explicit timestamp, got ev=%+v ok=%v err=%v", ev, ok, err)
	}

	// 5b. death_undo with explicit null timestamp
	undoNullPkt := `42/legacy,["message",{"type":"mob","subType":"report","data":{"action":"death_undo","id":{"mobId":"wulgaru","worldId":"sophia"},"data":{"num":1,"startedAt":null}}}]`
	ev, ok, err = ParseLegacyMessage(undoNullPkt, lookup, now)
	if err != nil || !ok || ev.Kind != "death_undo" || !ev.HasStartedAt || ev.StartedAt != nil {
		t.Fatalf("expected death_undo with HasStartedAt=true and StartedAt=nil, got ev=%+v ok=%v err=%v", ev, ok, err)
	}

	// 5c. death_undo with omitted startedAt
	undoOmittedPkt := `42/legacy,["message",{"type":"mob","subType":"report","data":{"action":"death_undo","id":{"mobId":"wulgaru","worldId":"sophia"},"data":{"num":1}}}]`
	ev, ok, err = ParseLegacyMessage(undoOmittedPkt, lookup, now)
	if err != nil || !ok || ev.Kind != "death_undo" || ev.HasStartedAt || ev.StartedAt != nil {
		t.Fatalf("expected death_undo with HasStartedAt=false, got ev=%+v ok=%v err=%v", ev, ok, err)
	}

	// 5d. snipe undo must be ignored
	snipeUndoPkt := `42/legacy,["message",{"type":"mob","subType":"report","data":{"action":"death_undo","id":{"mobId":"the_garlok","worldId":"malboro"},"data":{"num":1,"snipedNum":2}}}]`
	if _, ok, err := ParseLegacyMessage(snipeUndoPkt, lookup, now); err != nil || ok {
		t.Fatalf("expected snipe undo to be ignored, got ok=%v err=%v", ok, err)
	}

	// 6. mobworldkill:recentAdd with spawnedAt
	recentPkt := `42/legacy,["message",{"type":"mobworldkill","subType":"recentAdd","data":{"id":2510397,"mobId2":"thousand_cast_theda","worldId2":"halicarnassus","zoneInstance":null,"spawnedAt":"2026-12-13T16:31:00.151Z","killedAt":"2026-12-13T16:34:39.080Z","isFailed":false}}]`
	ev, ok, err = ParseLegacyMessage(recentPkt, lookup, now)
	if err != nil || !ok || ev.Kind != "recent_add" || ev.SpawnedAt == nil || ev.StartedAt == nil {
		t.Fatalf("expected valid recent_add event, got ev=%+v ok=%v err=%v", ev, ok, err)
	}
	if ev.SpawnedAt.Format(time.RFC3339Nano) != "2026-12-13T16:31:00.151Z" {
		t.Fatalf("unexpected SpawnedAt: %v", ev.SpawnedAt)
	}

	// 6b. mobworldkill:recentAdd with isFailed=true must be ignored
	failedPkt := `42/legacy,["message",{"type":"mobworldkill","subType":"recentAdd","data":{"id":2510397,"mobId2":"thousand_cast_theda","worldId2":"halicarnassus","zoneInstance":null,"spawnedAt":"2026-12-13T16:31:00.151Z","killedAt":"2026-12-13T16:34:39.080Z","isFailed":true}}]`
	if _, ok, err := ParseLegacyMessage(failedPkt, lookup, now); err != nil || ok {
		t.Fatalf("expected isFailed recentAdd to be ignored, got ok=%v err=%v", ok, err)
	}
}

func TestParseDCWindows(t *testing.T) {
	lookup := testLookup()
	raw := []byte(`{
		"success": true,
		"data": {
			"status": {
				"windows": [
					{"num": 1, "startedAt": "2026-12-13T08:34:41.490Z", "prevStartedAt": "2026-12-10T05:55:32.755Z", "mobId2": "lampalagua", "worldId2": "shiva", "zoneInstance": null, "snipedNum": 2, "failed": false},
					{"num": 1, "startedAt": null, "mobId2": "the_garlok", "worldId2": "malboro", "snipedNum": 3},
					{"num": 2, "startedAt": "2026-12-13T08:34:41.490Z", "mobId2": "wulgaru", "worldId2": "sophia"},
					{"num": 1, "startedAt": "2026-12-13T08:34:41.490Z", "mobId2": "forneus", "worldId2": "sophia"}
				]
			}
		}
	}`)

	entries, err := ParseDCWindows(raw, lookup)
	if err != nil {
		t.Fatalf("ParseDCWindows failed: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected exactly 1 valid S-rank window entry, got %d: %+v", len(entries), entries)
	}
	if entries[0].MobID != 2959 || entries[0].WorldID != 67 || entries[0].PrevStartedAt == nil {
		t.Fatalf("unexpected DC window entry: %+v", entries[0])
	}
}
