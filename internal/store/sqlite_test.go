package store_test

import (
	"bufio"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ssoe/HoneyHunts/internal/config"
	"github.com/ssoe/HoneyHunts/internal/engine"
	"github.com/ssoe/HoneyHunts/internal/seed"
	"github.com/ssoe/HoneyHunts/internal/sonar"
	"github.com/ssoe/HoneyHunts/internal/store"
	_ "modernc.org/sqlite"
)

func TestReplayRealSonarLogLogfile(t *testing.T) {
	logPath := filepath.Join("..", "..", "..", "sonar WSS log.log")
	f, err := os.Open(logPath)
	if err != nil {
		t.Skipf("sample sonar WSS log.log not present: %v", err)
	}
	defer f.Close()

	bundle, err := seed.Load(filepath.Join("..", "..", "data"))
	if err != nil {
		t.Fatalf("load bundle: %v", err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "replay.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()

	cfg := config.Load(filepath.Join(t.TempDir(), "none.env"))
	eng := engine.New(cfg, bundle, st, nil)

	sc := bufio.NewScanner(f)
	now := time.Now().UTC()
	parsedHunts, parsedFates := 0, 0
	for sc.Scan() {
		line := sc.Text()
		idx := strings.IndexByte(line, '{')
		if idx < 0 {
			continue
		}
		pkt, err := sonar.ParsePacket([]byte(line[idx:]), now)
		if err != nil {
			continue
		}
		if pkt.Hunt != nil {
			parsedHunts++
		}
		if pkt.Fate != nil {
			parsedFates++
		}
		eng.HandlePacket(pkt)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan sonar log: %v", err)
	}
	if parsedHunts == 0 || parsedFates == 0 {
		t.Fatalf("expected both Hunt and Fate packets parsed from real log, got hunts=%d fates=%d", parsedHunts, parsedFates)
	}

	nodes, err := st.LoadAllMappingNodes(context.Background())
	if err != nil {
		t.Fatalf("LoadAllMappingNodes: %v", err)
	}
	if len(nodes) == 0 {
		t.Fatal("expected B/A-rank mapping eliminations persisted from real Sonar WSS log")
	}
}

func TestMigrateLegacyMobStatesSchemaAndBackfill(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "upgrade.db")

	// 1. Create a pre-Faloop mob_states table WITHOUT kill_source, last_sonar_killed_at, faloop_prev_killed_at.
	rawDB, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath))
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	const oldSchema = `
CREATE TABLE mob_states (
	world_id         INTEGER NOT NULL,
	mob_id           INTEGER NOT NULL,
	instance_id      INTEGER NOT NULL DEFAULT 0,
	territory_id     INTEGER NOT NULL DEFAULT 0,
	rank             TEXT NOT NULL DEFAULT '',
	status           TEXT NOT NULL DEFAULT 'unknown',
	active_actor_id  INTEGER NOT NULL DEFAULT 0,
	current_hp       INTEGER NOT NULL DEFAULT 0,
	max_hp           INTEGER NOT NULL DEFAULT 0,
	players          INTEGER NOT NULL DEFAULT 0,
	last_point_id    INTEGER NOT NULL DEFAULT 0,
	last_world_x     REAL NOT NULL DEFAULT 0,
	last_world_y     REAL NOT NULL DEFAULT 0,
	last_spawned_at  INTEGER NOT NULL DEFAULT 0,
	last_killed_at   INTEGER NOT NULL DEFAULT 0,
	last_seen_at     INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (world_id, mob_id, instance_id)
);
INSERT INTO mob_states (world_id, mob_id, instance_id, territory_id, rank, status, last_killed_at, last_seen_at)
VALUES (33, 4375, 0, 398, 'S', 'dead', 1750000000, 1750000000);
INSERT INTO mob_states (world_id, mob_id, instance_id, territory_id, rank, status, last_killed_at, last_seen_at)
VALUES (33, 2962, 0, 134, 'S', 'unknown', 0, 1750000100);
`
	if _, err := rawDB.Exec(oldSchema); err != nil {
		_ = rawDB.Close()
		t.Fatalf("seed legacy schema: %v", err)
	}
	_ = rawDB.Close()

	// 2. First Open() must migrate via PRAGMA table_info and backfill existing kills as 'sonar'.
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open first upgrade failed: %v", err)
	}
	recs, err := st.LoadAllMobStates(context.Background())
	if err != nil {
		_ = st.Close()
		t.Fatalf("LoadAllMobStates failed: %v", err)
	}
	_ = st.Close()

	byMob := make(map[uint32]store.MobStateRecord, len(recs))
	for _, r := range recs {
		byMob[r.MobID] = r
	}
	if r := byMob[4375]; r.KillSource != "sonar" || r.LastSonarKilledAt != 1750000000 || r.FaloopPrevKilledAt != 0 {
		t.Fatalf("expected existing kill backfilled as sonar, got %+v", r)
	}
	if r := byMob[2962]; r.KillSource != "" || r.LastSonarKilledAt != 0 {
		t.Fatalf("expected unknown mob with last_killed_at=0 to remain kill_source='', got %+v", r)
	}

	// 3. Second Open() must be 100% idempotent and preserve newly persisted Faloop fields.
	st2, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open second (idempotent) failed: %v", err)
	}
	defer st2.Close()

	if err := st2.UpsertMobState(context.Background(), store.MobStateRecord{
		WorldID:            33,
		MobID:              2962,
		InstanceID:         0,
		TerritoryID:        134,
		Rank:               seed.RankS,
		Status:             "dead",
		LastKilledAt:       1750500000,
		LastSeenAt:         1750500000,
		KillSource:         "faloop",
		LastSonarKilledAt:  1750000000,
		FaloopPrevKilledAt: 1750000000,
	}); err != nil {
		t.Fatalf("UpsertMobState with faloop fields failed: %v", err)
	}
	recs2, err := st2.LoadAllMobStates(context.Background())
	if err != nil {
		t.Fatalf("LoadAllMobStates after upsert failed: %v", err)
	}
	for _, r := range recs2 {
		if r.MobID == 2962 {
			if r.KillSource != "faloop" || r.LastSonarKilledAt != 1750000000 || r.FaloopPrevKilledAt != 1750000000 {
				t.Fatalf("faloop fields did not round-trip: %+v", r)
			}
		}
	}
}
