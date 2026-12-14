package store

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/ssoe/HoneyHunts/internal/seed"
	_ "modernc.org/sqlite"
)

type MobStateRecord struct {
	WorldID            uint16
	MobID              uint32
	InstanceID         uint8
	TerritoryID        uint32
	Rank               seed.Rank
	Status             string // "alive", "dead", "unknown"
	ActiveActorID      uint64
	CurrentHP          int64
	MaxHP              int64
	Players            int
	LastPointID        uint32
	LastWorldX         float64
	LastWorldY         float64
	LastSpawnedAt      int64  // 0 if unset
	LastKilledAt       int64  // 0 if unset
	LastSeenAt         int64
	KillSource         string // "", "sonar", "faloop"
	LastSonarKilledAt  int64  // 0 if unset
	FaloopPrevKilledAt int64  // 0 if unset
}

type MappingNodeRecord struct {
	WorldID          uint16
	TerritoryID      uint32
	InstanceID       uint8
	PointID          uint32
	CycleStartedAt   int64
	EliminatedAt     int64
	EliminatedByRank seed.Rank
	EliminatedByMob  uint32
	IsARankAlive     bool
}

type MaintenanceRecord struct {
	ScopeKey string // "global", "region:EU", "dc:7", "world:33"
	Region   string
	DCID     uint16
	WorldID  uint16
	EndedAt  int64
	Note     string
}

type ActiveMessageRecord struct {
	Kind         string // "srank", "ssminion", "fate"
	EntityKey    string
	WebhookURL   string
	MessageID    string
	FirstSeenAt  int64
	MapURL       string
	LastHP       int64
	LastPlayers  int
	LastProgress int
	LastStatus   int
	UpdatedAt    int64
}

type FateHistoryRecord struct {
	ID         int64
	FateID     uint32
	WorldID    uint16
	InstanceID uint8
	Status     int
	Progress   int
	StartTime  int64
	FirstSeen  int64
	UpdatedAt  int64
}

type SQLiteStore struct {
	db *sql.DB
}

func Open(path string) (*SQLiteStore, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("mkdir db dir: %w", err)
		}
	}

	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)", filepath.ToSlash(path))
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Single writer connection guarantees zero SQLITE_BUSY contention.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	s := &SQLiteStore{db: db}
	if err := s.initSchema(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *SQLiteStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *SQLiteStore) initSchema() error {
	const schema = `
CREATE TABLE IF NOT EXISTS mob_states (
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
	last_spawned_at       INTEGER NOT NULL DEFAULT 0,
	last_killed_at        INTEGER NOT NULL DEFAULT 0,
	last_seen_at          INTEGER NOT NULL DEFAULT 0,
	kill_source           TEXT NOT NULL DEFAULT '',
	last_sonar_killed_at  INTEGER NOT NULL DEFAULT 0,
	faloop_prev_killed_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (world_id, mob_id, instance_id)
);

CREATE TABLE IF NOT EXISTS mapping_nodes (
	world_id             INTEGER NOT NULL,
	territory_id         INTEGER NOT NULL,
	instance_id          INTEGER NOT NULL DEFAULT 0,
	point_id             INTEGER NOT NULL,
	cycle_started_at     INTEGER NOT NULL,
	eliminated_at        INTEGER NOT NULL,
	eliminated_by_rank   TEXT NOT NULL,
	eliminated_by_mob_id INTEGER NOT NULL,
	is_a_rank_alive      INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (world_id, territory_id, instance_id, point_id)
);

CREATE INDEX IF NOT EXISTS idx_mapping_zone
	ON mapping_nodes (world_id, territory_id, instance_id);

CREATE TABLE IF NOT EXISTS maintenance_state (
	scope_key TEXT PRIMARY KEY,
	region    TEXT NOT NULL DEFAULT '',
	dc_id     INTEGER NOT NULL DEFAULT 0,
	world_id  INTEGER NOT NULL DEFAULT 0,
	ended_at  INTEGER NOT NULL,
	note      TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS active_messages (
	kind          TEXT NOT NULL,
	entity_key    TEXT NOT NULL,
	webhook_url   TEXT NOT NULL,
	message_id    TEXT NOT NULL,
	first_seen_at INTEGER NOT NULL,
	map_url       TEXT NOT NULL DEFAULT '',
	last_hp       INTEGER NOT NULL DEFAULT 0,
	last_players  INTEGER NOT NULL DEFAULT 0,
	last_progress INTEGER NOT NULL DEFAULT 0,
	last_status   INTEGER NOT NULL DEFAULT 0,
	updated_at    INTEGER NOT NULL,
	PRIMARY KEY (kind, entity_key)
);

CREATE TABLE IF NOT EXISTS fate_history (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	fate_id     INTEGER NOT NULL,
	world_id    INTEGER NOT NULL,
	instance_id INTEGER NOT NULL DEFAULT 0,
	status      INTEGER NOT NULL,
	progress    INTEGER NOT NULL DEFAULT 0,
	start_time  INTEGER NOT NULL DEFAULT 0,
	first_seen  INTEGER NOT NULL,
	updated_at  INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_fate_history_lookup
	ON fate_history (fate_id, world_id, instance_id, id DESC);
`
	if _, err := s.db.Exec(schema); err != nil {
		return err
	}
	return s.migrateMobStatesColumns()
}

func (s *SQLiteStore) migrateMobStatesColumns() error {
	rows, err := s.db.Query(`PRAGMA table_info(mob_states)`)
	if err != nil {
		return fmt.Errorf("inspect mob_states columns: %w", err)
	}
	existing := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, ctype string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan table_info(mob_states): %w", err)
		}
		existing[name] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate table_info(mob_states): %w", err)
	}
	_ = rows.Close()

	additions := []struct {
		col string
		ddl string
	}{
		{"kill_source", `ALTER TABLE mob_states ADD COLUMN kill_source TEXT NOT NULL DEFAULT ''`},
		{"last_sonar_killed_at", `ALTER TABLE mob_states ADD COLUMN last_sonar_killed_at INTEGER NOT NULL DEFAULT 0`},
		{"faloop_prev_killed_at", `ALTER TABLE mob_states ADD COLUMN faloop_prev_killed_at INTEGER NOT NULL DEFAULT 0`},
	}
	for _, a := range additions {
		if !existing[a.col] {
			if _, err := s.db.Exec(a.ddl); err != nil {
				return fmt.Errorf("add column %s: %w", a.col, err)
			}
		}
	}

	// One-time upgrade backfill: protect all existing Sonar/legacy kills as 'sonar'.
	if _, err := s.db.Exec(`
		UPDATE mob_states
		SET kill_source = 'sonar',
		    last_sonar_killed_at = last_killed_at
		WHERE last_killed_at > 0 AND kill_source = ''`); err != nil {
		return fmt.Errorf("backfill sonar kill_source: %w", err)
	}
	return nil
}

func (s *SQLiteStore) LoadAllMobStates(ctx context.Context) ([]MobStateRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT world_id, mob_id, instance_id, territory_id, rank, status, active_actor_id,
		       current_hp, max_hp, players, last_point_id, last_world_x, last_world_y,
		       last_spawned_at, last_killed_at, last_seen_at,
		       kill_source, last_sonar_killed_at, faloop_prev_killed_at
		FROM mob_states`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []MobStateRecord
	for rows.Next() {
		var r MobStateRecord
		var rankStr string
		var actorID int64
		if err := rows.Scan(
			&r.WorldID, &r.MobID, &r.InstanceID, &r.TerritoryID, &rankStr, &r.Status, &actorID,
			&r.CurrentHP, &r.MaxHP, &r.Players, &r.LastPointID, &r.LastWorldX, &r.LastWorldY,
			&r.LastSpawnedAt, &r.LastKilledAt, &r.LastSeenAt,
			&r.KillSource, &r.LastSonarKilledAt, &r.FaloopPrevKilledAt,
		); err != nil {
			return nil, err
		}
		r.Rank = seed.Rank(rankStr)
		r.ActiveActorID = uint64(actorID)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) UpsertMobState(ctx context.Context, r MobStateRecord) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO mob_states (
			world_id, mob_id, instance_id, territory_id, rank, status, active_actor_id,
			current_hp, max_hp, players, last_point_id, last_world_x, last_world_y,
			last_spawned_at, last_killed_at, last_seen_at,
			kill_source, last_sonar_killed_at, faloop_prev_killed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(world_id, mob_id, instance_id) DO UPDATE SET
			territory_id          = excluded.territory_id,
			rank                  = excluded.rank,
			status                = excluded.status,
			active_actor_id       = excluded.active_actor_id,
			current_hp            = excluded.current_hp,
			max_hp                = excluded.max_hp,
			players               = excluded.players,
			last_point_id         = excluded.last_point_id,
			last_world_x          = excluded.last_world_x,
			last_world_y          = excluded.last_world_y,
			last_spawned_at       = excluded.last_spawned_at,
			last_killed_at        = excluded.last_killed_at,
			last_seen_at          = excluded.last_seen_at,
			kill_source           = excluded.kill_source,
			last_sonar_killed_at  = excluded.last_sonar_killed_at,
			faloop_prev_killed_at = excluded.faloop_prev_killed_at
	`,
		r.WorldID, r.MobID, r.InstanceID, r.TerritoryID, string(r.Rank), r.Status, int64(r.ActiveActorID),
		r.CurrentHP, r.MaxHP, r.Players, r.LastPointID, r.LastWorldX, r.LastWorldY,
		r.LastSpawnedAt, r.LastKilledAt, r.LastSeenAt,
		r.KillSource, r.LastSonarKilledAt, r.FaloopPrevKilledAt,
	)
	return err
}

func (s *SQLiteStore) LoadAllMappingNodes(ctx context.Context) ([]MappingNodeRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT world_id, territory_id, instance_id, point_id, cycle_started_at,
		       eliminated_at, eliminated_by_rank, eliminated_by_mob_id, is_a_rank_alive
		FROM mapping_nodes`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []MappingNodeRecord
	for rows.Next() {
		var r MappingNodeRecord
		var rankStr string
		var aliveInt int
		if err := rows.Scan(
			&r.WorldID, &r.TerritoryID, &r.InstanceID, &r.PointID, &r.CycleStartedAt,
			&r.EliminatedAt, &rankStr, &r.EliminatedByMob, &aliveInt,
		); err != nil {
			return nil, err
		}
		r.EliminatedByRank = seed.Rank(rankStr)
		r.IsARankAlive = aliveInt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) UpsertMappingNode(ctx context.Context, r MappingNodeRecord) error {
	aliveInt := 0
	if r.IsARankAlive {
		aliveInt = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO mapping_nodes (
			world_id, territory_id, instance_id, point_id, cycle_started_at,
			eliminated_at, eliminated_by_rank, eliminated_by_mob_id, is_a_rank_alive
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(world_id, territory_id, instance_id, point_id) DO UPDATE SET
			cycle_started_at     = excluded.cycle_started_at,
			eliminated_at        = excluded.eliminated_at,
			eliminated_by_rank   = excluded.eliminated_by_rank,
			eliminated_by_mob_id = excluded.eliminated_by_mob_id,
			is_a_rank_alive      = excluded.is_a_rank_alive
	`,
		r.WorldID, r.TerritoryID, r.InstanceID, r.PointID, r.CycleStartedAt,
		r.EliminatedAt, string(r.EliminatedByRank), r.EliminatedByMob, aliveInt,
	)
	return err
}

func (s *SQLiteStore) ResetZoneMapping(ctx context.Context, worldID uint16, territoryID uint32, instanceID uint8) error {
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM mapping_nodes
		WHERE world_id = ? AND territory_id = ? AND instance_id = ?`,
		worldID, territoryID, instanceID,
	)
	return err
}

func (s *SQLiteStore) DeleteMappingBefore(ctx context.Context, worldID uint16, territoryID uint32, instanceID uint8, beforeEpoch int64) (int64, error) {
	var res sql.Result
	var err error
	if beforeEpoch <= 0 {
		res, err = s.db.ExecContext(ctx, `
			DELETE FROM mapping_nodes
			WHERE world_id = ? AND territory_id = ? AND instance_id = ?`,
			worldID, territoryID, instanceID,
		)
	} else {
		res, err = s.db.ExecContext(ctx, `
			DELETE FROM mapping_nodes
			WHERE world_id = ? AND territory_id = ? AND instance_id = ? AND eliminated_at < ?`,
			worldID, territoryID, instanceID, beforeEpoch,
		)
	}
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *SQLiteStore) LoadAllMaintenance(ctx context.Context) ([]MaintenanceRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT scope_key, region, dc_id, world_id, ended_at, note
		FROM maintenance_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []MaintenanceRecord
	for rows.Next() {
		var r MaintenanceRecord
		if err := rows.Scan(&r.ScopeKey, &r.Region, &r.DCID, &r.WorldID, &r.EndedAt, &r.Note); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) SaveMaintenance(ctx context.Context, r MaintenanceRecord, affectedWorlds []uint16) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO maintenance_state (scope_key, region, dc_id, world_id, ended_at, note)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(scope_key) DO UPDATE SET
			ended_at = excluded.ended_at,
			note     = excluded.note
	`, r.ScopeKey, r.Region, r.DCID, r.WorldID, r.EndedAt, r.Note); err != nil {
		return err
	}

	if len(affectedWorlds) == 0 && r.WorldID == 0 && r.DCID == 0 && r.Region == "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM mapping_nodes WHERE eliminated_at < ?`, r.EndedAt); err != nil {
			return err
		}
	} else {
		for _, wid := range affectedWorlds {
			if _, err := tx.ExecContext(ctx, `DELETE FROM mapping_nodes WHERE world_id = ? AND eliminated_at < ?`, wid, r.EndedAt); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// RecordFateTransition updates the active in-progress FATE occurrence for (fateID, worldID, instanceID)
// or inserts a new occurrence when a brand-new FATE cycle begins.
func (s *SQLiteStore) RecordFateTransition(ctx context.Context, fateID uint32, worldID uint16, instanceID uint8, status int, progress int, startTime int64, nowUnix int64) error {
	var existingID int64
	var existingStatus int
	var existingStart int64
	var existingUpdated int64

	err := s.db.QueryRowContext(ctx, `
		SELECT id, status, start_time, updated_at
		FROM fate_history
		WHERE fate_id = ? AND world_id = ? AND instance_id = ?
		ORDER BY id DESC LIMIT 1
	`, fateID, worldID, instanceID).Scan(&existingID, &existingStatus, &existingStart, &existingUpdated)

	if err == nil {
		sameRun := false
		if startTime > 0 && existingStart == startTime {
			sameRun = true
		} else if existingStatus == 1 && existingStart == 0 && (nowUnix-existingUpdated) < 2400 {
			// Transition from Status=1 (StartTime=0, waiting for NPC trigger) to Status=2/3/4
			sameRun = true
		} else if (existingStatus == 1 || existingStatus == 2) && startTime == 0 && (nowUnix-existingUpdated) < 2400 {
			sameRun = true
		}

		if sameRun {
			newStart := existingStart
			if startTime > 0 {
				newStart = startTime
			}
			_, err := s.db.ExecContext(ctx, `
				UPDATE fate_history
				SET status = ?, progress = ?, start_time = ?, updated_at = ?
				WHERE id = ?
			`, status, progress, newStart, nowUnix, existingID)
			return err
		}
	}

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO fate_history (fate_id, world_id, instance_id, status, progress, start_time, first_seen, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, fateID, worldID, instanceID, status, progress, startTime, nowUnix, nowUnix)
	return err
}

func (s *SQLiteStore) GetRecentFateHistory(ctx context.Context, fateID uint32, worldID uint16, instanceID uint8, limit int) ([]FateHistoryRecord, int, error) {
	if limit <= 0 {
		limit = 5
	}
	// Fetch up to max(limit, 15) rows so we can compute consecutive Completed streak accurately too.
	fetchN := limit
	if fetchN < 15 {
		fetchN = 15
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, fate_id, world_id, instance_id, status, progress, start_time, first_seen, updated_at
		FROM fate_history
		WHERE fate_id = ? AND world_id = ? AND instance_id = ?
		ORDER BY id DESC
		LIMIT ?
	`, fateID, worldID, instanceID, fetchN)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var all []FateHistoryRecord
	for rows.Next() {
		var r FateHistoryRecord
		if err := rows.Scan(&r.ID, &r.FateID, &r.WorldID, &r.InstanceID, &r.Status, &r.Progress, &r.StartTime, &r.FirstSeen, &r.UpdatedAt); err != nil {
			return nil, 0, err
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	streak := 0
	for _, r := range all {
		if r.Status == 1 || r.Status == 2 {
			// Active/in-progress FATE doesn't break or increment completed streak yet
			continue
		}
		if r.Status == 3 {
			streak++
		} else {
			break
		}
	}

	if len(all) > limit {
		all = all[:limit]
	}
	return all, streak, nil
}

func (s *SQLiteStore) LoadActiveMessages(ctx context.Context) ([]ActiveMessageRecord, error) {
	cutoff := time.Now().Unix() - 24*3600
	_, _ = s.db.ExecContext(ctx, `DELETE FROM active_messages WHERE updated_at < ?`, cutoff)

	rows, err := s.db.QueryContext(ctx, `
		SELECT kind, entity_key, webhook_url, message_id, first_seen_at, map_url,
		       last_hp, last_players, last_progress, last_status, updated_at
		FROM active_messages`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ActiveMessageRecord
	for rows.Next() {
		var r ActiveMessageRecord
		if err := rows.Scan(
			&r.Kind, &r.EntityKey, &r.WebhookURL, &r.MessageID, &r.FirstSeenAt, &r.MapURL,
			&r.LastHP, &r.LastPlayers, &r.LastProgress, &r.LastStatus, &r.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) UpsertActiveMessage(ctx context.Context, r ActiveMessageRecord) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO active_messages (
			kind, entity_key, webhook_url, message_id, first_seen_at, map_url,
			last_hp, last_players, last_progress, last_status, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(kind, entity_key) DO UPDATE SET
			webhook_url   = excluded.webhook_url,
			message_id    = excluded.message_id,
			map_url       = excluded.map_url,
			last_hp       = excluded.last_hp,
			last_players  = excluded.last_players,
			last_progress = excluded.last_progress,
			last_status   = excluded.last_status,
			updated_at    = excluded.updated_at
	`,
		r.Kind, r.EntityKey, r.WebhookURL, r.MessageID, r.FirstSeenAt, r.MapURL,
		r.LastHP, r.LastPlayers, r.LastProgress, r.LastStatus, r.UpdatedAt,
	)
	return err
}

func (s *SQLiteStore) DeleteActiveMessage(ctx context.Context, kind, entityKey string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM active_messages WHERE kind = ? AND entity_key = ?`, kind, entityKey)
	return err
}

// ImportLegacyHuntsDB performs a safe one-time migration of recent S-rank death timers and post-death
// mapping points from a legacy HoneyHunts SQLite hunts.db when mob_states is currently empty.
func (s *SQLiteStore) ImportLegacyHuntsDB(ctx context.Context, legacyPath string, bundle *seed.Bundle, snapRadius float64) (int, int, error) {
	if legacyPath == "" {
		return 0, 0, nil
	}
	if _, err := os.Stat(legacyPath); err != nil {
		return 0, 0, nil
	}

	var existingCount int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mob_states`).Scan(&existingCount); err != nil {
		return 0, 0, err
	}
	if existingCount > 0 {
		return 0, 0, nil
	}

	legacyDSN := fmt.Sprintf("file:%s?mode=ro", filepath.ToSlash(legacyPath))
	ldb, err := sql.Open("sqlite", legacyDSN)
	if err != nil {
		return 0, 0, err
	}
	defer ldb.Close()

	cutoff := time.Now().Unix() - 14*86400
	rows, err := ldb.QueryContext(ctx, `
		SELECT world_id, hunt_id, COALESCE(instance, 0) AS inst, MAX(CAST(deathtimer AS INTEGER)) AS latest_dt
		FROM hunts
		WHERE deathtimer IS NOT NULL AND CAST(deathtimer AS INTEGER) >= ?
		GROUP BY world_id, hunt_id, inst
	`, cutoff)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()

	type zkey struct {
		worldID uint16
		zoneID  uint32
		inst    uint8
	}
	latestDeathByZone := make(map[zkey]int64)
	deathsImported := 0

	for rows.Next() {
		var wid, hid, inst int
		var dt int64
		if err := rows.Scan(&wid, &hid, &inst, &dt); err != nil {
			continue
		}
		mob, ok := bundle.Mobs[uint32(hid)]
		if !ok || mob.Rank != seed.RankS {
			continue
		}
		rec := MobStateRecord{
			WorldID:           uint16(wid),
			MobID:             uint32(hid),
			InstanceID:        uint8(inst),
			TerritoryID:       mob.TerritoryID,
			Rank:              seed.RankS,
			Status:            "dead",
			LastKilledAt:      dt,
			LastSeenAt:        dt,
			KillSource:        "sonar",
			LastSonarKilledAt: dt,
		}
		if err := s.UpsertMobState(ctx, rec); err == nil {
			deathsImported++
			zk := zkey{uint16(wid), mob.TerritoryID, uint8(inst)}
			if dt > latestDeathByZone[zk] {
				latestDeathByZone[zk] = dt
			}
		}
	}
	if err := rows.Err(); err != nil {
		return deathsImported, 0, err
	}

	mrows, err := ldb.QueryContext(ctx, `
		SELECT hunt_id, world_id, COALESCE(instance, 0), zone_id, CAST(timestamp AS INTEGER), rawX, rawY
		FROM mapping
		WHERE timestamp IS NOT NULL AND rawX IS NOT NULL AND rawY IS NOT NULL
		ORDER BY CAST(timestamp AS INTEGER) ASC
	`)
	if err != nil {
		return deathsImported, 0, nil
	}
	defer mrows.Close()

	maxDistSq := snapRadius * snapRadius
	nodesImported := 0
	for mrows.Next() {
		var hid, wid, inst, zid int
		var ts int64
		var rawXStr, rawYStr string
		if err := mrows.Scan(&hid, &wid, &inst, &zid, &ts, &rawXStr, &rawYStr); err != nil {
			continue
		}
		mob, ok := bundle.Mobs[uint32(hid)]
		if !ok || (mob.Rank != seed.RankB && mob.Rank != seed.RankA && mob.Rank != seed.RankS) {
			continue
		}
		zk := zkey{uint16(wid), uint32(zid), uint8(inst)}
		lastDeath := latestDeathByZone[zk]
		if lastDeath > 0 && ts < lastDeath {
			continue
		}
		wx, err1 := strconv.ParseFloat(rawXStr, 64)
		wy, err2 := strconv.ParseFloat(rawYStr, 64)
		if err1 != nil || err2 != nil {
			continue
		}

		pts := bundle.PointsByZone[uint32(zid)]
		bestDistSq := math.MaxFloat64
		var bestPt seed.SpawnPoint
		found := false
		for _, pt := range pts {
			dx, dy := pt.WorldX-wx, pt.WorldY-wy
			d2 := dx*dx + dy*dy
			if d2 <= maxDistSq && d2 < bestDistSq {
				bestDistSq = d2
				bestPt = pt
				found = true
			}
		}
		if !found {
			continue
		}
		cycleStart := lastDeath
		if cycleStart == 0 {
			cycleStart = ts
		}
		if err := s.UpsertMappingNode(ctx, MappingNodeRecord{
			WorldID:          uint16(wid),
			TerritoryID:      uint32(zid),
			InstanceID:       uint8(inst),
			PointID:          bestPt.PointID,
			CycleStartedAt:   cycleStart,
			EliminatedAt:     ts,
			EliminatedByRank: mob.Rank,
			EliminatedByMob:  uint32(hid),
			IsARankAlive:     false,
		}); err == nil {
			nodesImported++
		}
	}
	if err := mrows.Err(); err != nil {
		return deathsImported, nodesImported, err
	}

	return deathsImported, nodesImported, nil
}
