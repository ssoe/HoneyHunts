package engine

import (
	"context"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/ssoe/HoneyHunts/internal/config"
	"github.com/ssoe/HoneyHunts/internal/seed"
	"github.com/ssoe/HoneyHunts/internal/sonar"
	"github.com/ssoe/HoneyHunts/internal/store"
)

const (
	KillSourceNone   = ""
	KillSourceSonar  = "sonar"
	KillSourceFaloop = "faloop"
)

type CyclePhase string

const (
	PhaseUnknown  CyclePhase = "unknown"
	PhaseAlive    CyclePhase = "alive"
	PhaseCooldown CyclePhase = "cooldown"
	PhaseOpen     CyclePhase = "open"
	PhaseCapped   CyclePhase = "capped"
)

type CycleWindow struct {
	Phase        CyclePhase
	IsPostMaint  bool
	CycleStartAt *time.Time
	MinOpenAt    *time.Time
	MaxOpenAt    *time.Time
	ProgressPct  float64
}

// Notification types sent by Engine to the Discord webhook notifier.

type SRankNotification struct {
	World     seed.World
	Zone      seed.Zone
	Mob       seed.HuntMob
	Instance  uint8
	ActorID   uint64
	CurrentHP int64
	MaxHP     int64
	Players   int
	WorldX    float64
	WorldY    float64
	MapX      float64
	MapY      float64
	EventTime time.Time
}

type SSMinionNotification struct {
	World     seed.World
	Zone      seed.Zone
	Mob       seed.HuntMob
	Instance  uint8
	ActorID   uint64
	MapX      float64
	MapY      float64
	EventTime time.Time
}

type FateNotification struct {
	World       seed.World
	Zone        seed.Zone
	Fate        seed.TrackedFate
	Instance    uint8
	Status      int
	Progress    int
	StartTimeMs int64
	DurationMs  int64
	MapX        float64
	MapY        float64
	Streak      int
	EventTime   time.Time
}

type NotificationSink interface {
	OnSRankAlive(SRankNotification)
	OnSRankDead(SRankNotification)
	OnSRankSilentDeadEdit(SRankNotification)
	OnSSBossAlive(SRankNotification)
	OnSSBossDead(SRankNotification)
	OnSSMinionSpawn(SSMinionNotification)
	OnSSMinionDead(SSMinionNotification)
	OnFateUpdate(FateNotification)
}

type ZoneMapSnapshot struct {
	World           seed.World
	Zone            seed.Zone
	Mob             seed.HuntMob
	Instance        uint8
	Points          []seed.SpawnPoint
	Aetherytes      []seed.Aetheryte
	Eliminated      map[uint32]store.MappingNodeRecord
	MobState        *store.MobStateRecord
	Window          CycleWindow
	RemainingPoints []seed.SpawnPoint
}

type mobKey struct {
	WorldID    uint16
	MobID      uint32
	InstanceID uint8
}

type zoneInstKey struct {
	WorldID     uint16
	TerritoryID uint32
	InstanceID  uint8
}

type mappingKey struct {
	WorldID     uint16
	TerritoryID uint32
	InstanceID  uint8
	PointID     uint32
}

type liveMobState struct {
	store.MobStateRecord
	snappedActorID        uint64
	pendingFaloopKillUnix int64
	pendingFaloopPrevUnix int64
}

type ssSessionState struct {
	StartedAt     time.Time
	NotifiedSpawn bool
	DeadActors    map[uint64]time.Time
}

type fateObservation struct {
	Status      int
	Progress    int
	StartTimeMs int64
	ObservedAt  time.Time
}

type Engine struct {
	cfg    config.Config
	bundle *seed.Bundle
	store  *store.SQLiteStore
	sink   NotificationSink

	mu              sync.RWMutex
	mobs            map[mobKey]*liveMobState
	mapping         map[mappingKey]*store.MappingNodeRecord
	cycleStarts     map[zoneInstKey]int64
	globalMaintAt   int64
	worldMaintAt    map[uint16]int64
	ssSessions      map[zoneInstKey]*ssSessionState
	lastFateObs     map[mobKey]fateObservation
	faloopUndoCache map[mobKey]faloopMappingSnapshot
}

func New(cfg config.Config, bundle *seed.Bundle, st *store.SQLiteStore, sink NotificationSink) *Engine {
	return &Engine{
		cfg:             cfg,
		bundle:          bundle,
		store:           st,
		sink:            sink,
		mobs:            make(map[mobKey]*liveMobState),
		mapping:         make(map[mappingKey]*store.MappingNodeRecord),
		cycleStarts:     make(map[zoneInstKey]int64),
		worldMaintAt:    make(map[uint16]int64),
		ssSessions:      make(map[zoneInstKey]*ssSessionState),
		lastFateObs:     make(map[mobKey]fateObservation),
		faloopUndoCache: make(map[mobKey]faloopMappingSnapshot),
	}
}

func (e *Engine) Hydrate(ctx context.Context) error {
	if e.store == nil {
		return nil
	}

	maintRecs, err := e.store.LoadAllMaintenance(ctx)
	if err != nil {
		return err
	}
	mobRecs, err := e.store.LoadAllMobStates(ctx)
	if err != nil {
		return err
	}
	mapRecs, err := e.store.LoadAllMappingNodes(ctx)
	if err != nil {
		return err
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	for _, r := range maintRecs {
		switch {
		case r.WorldID != 0:
			if r.EndedAt > e.worldMaintAt[r.WorldID] {
				e.worldMaintAt[r.WorldID] = r.EndedAt
			}
		case r.DCID != 0:
			for wid, w := range e.bundle.Worlds {
				if w.DCID == r.DCID && r.EndedAt > e.worldMaintAt[wid] {
					e.worldMaintAt[wid] = r.EndedAt
				}
			}
		case r.Region != "":
			for wid, w := range e.bundle.Worlds {
				if w.Region == r.Region && r.EndedAt > e.worldMaintAt[wid] {
					e.worldMaintAt[wid] = r.EndedAt
				}
			}
		default:
			if r.EndedAt > e.globalMaintAt {
				e.globalMaintAt = r.EndedAt
			}
		}
	}

	for _, m := range mobRecs {
		lm := &liveMobState{MobStateRecord: m}
		if m.ActiveActorID != 0 && m.LastPointID != 0 {
			lm.snappedActorID = m.ActiveActorID
		}
		e.mobs[mobKey{m.WorldID, m.MobID, m.InstanceID}] = lm
		if m.Rank == seed.RankS && m.LastKilledAt > 0 {
			zik := zoneInstKey{m.WorldID, m.TerritoryID, m.InstanceID}
			if m.LastKilledAt > e.cycleStarts[zik] {
				e.cycleStarts[zik] = m.LastKilledAt
			}
		}
	}

	for _, n := range mapRecs {
		cp := n
		e.mapping[mappingKey{n.WorldID, n.TerritoryID, n.InstanceID, n.PointID}] = &cp
		zik := zoneInstKey{n.WorldID, n.TerritoryID, n.InstanceID}
		if n.CycleStartedAt > e.cycleStarts[zik] {
			e.cycleStarts[zik] = n.CycleStartedAt
		}
	}
	return nil
}

func (e *Engine) HandlePacket(pkt sonar.Packet) {
	switch {
	case pkt.Hunt != nil:
		e.HandleHunt(*pkt.Hunt)
	case pkt.Fate != nil:
		e.HandleFate(*pkt.Fate)
	}
}

func (e *Engine) HandleHunt(ev sonar.HuntEvent) {
	world, knownWorld := e.bundle.Worlds[ev.WorldID]
	if !knownWorld {
		return
	}
	mob, knownMob := e.bundle.Mobs[ev.MobID]
	if !knownMob {
		return
	}
	zone, knownZone := e.bundle.Zones[ev.ZoneID]
	if !knownZone && mob.TerritoryID != 0 {
		zone, knownZone = e.bundle.Zones[mob.TerritoryID]
	}

	now := ev.ReceivedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowUnix := now.Unix()

	// Special handling for SS Minions (multiple minions share the same MobID in a zone/instance).
	if mob.IsSSMinion() {
		if knownZone {
			e.handleSSMinion(ev, world, zone, mob, now)
		}
		return
	}

	var notifyAlive *SRankNotification
	var notifyDead *SRankNotification
	isSSBoss := mob.IsSSBoss()

	e.mu.Lock()
	key := mobKey{ev.WorldID, ev.MobID, ev.InstanceID}
	state, exists := e.mobs[key]
	if !exists {
		state = &liveMobState{
			MobStateRecord: store.MobStateRecord{
				WorldID:     ev.WorldID,
				MobID:       ev.MobID,
				InstanceID:  ev.InstanceID,
				TerritoryID: ev.ZoneID,
				Rank:        mob.Rank,
				Status:      "unknown",
			},
		}
		e.mobs[key] = state
	}

	prevStatus := state.Status
	prevActor := state.ActiveActorID
	isNewActor := ev.ActorID != 0 && ev.ActorID != prevActor

	state.TerritoryID = ev.ZoneID
	state.Rank = mob.Rank
	state.CurrentHP = ev.CurrentHP
	state.MaxHP = ev.MaxHP
	state.Players = ev.Players
	state.LastWorldX = ev.Coords.X
	state.LastWorldY = ev.Coords.Y
	state.LastSeenAt = nowUnix

	isKilled := (ev.MaxHP > 0 && ev.HPRatio() < e.cfg.LowHpKillRatio) || (ev.CurrentHP <= 0 && (prevStatus == "alive" || ev.MaxHP > 0))
	if isKilled {
		deadActor := ev.ActorID
		if deadActor == 0 {
			deadActor = prevActor
		}
		wasTransition := e.markDeadLocked(state, mob, nowUnix)
		if wasTransition && knownZone && (mob.Rank == seed.RankS || isSSBoss) {
			mx, my := zone.WorldToMap(state.LastWorldX, state.LastWorldY)
			notifyDead = &SRankNotification{
				World:     world,
				Zone:      zone,
				Mob:       mob,
				Instance:  ev.InstanceID,
				ActorID:   deadActor,
				CurrentHP: 0,
				MaxHP:     ev.MaxHP,
				Players:   ev.Players,
				WorldX:    state.LastWorldX,
				WorldY:    state.LastWorldY,
				MapX:      mx,
				MapY:      my,
				EventTime: now,
			}
		}
		e.mu.Unlock()

		if notifyDead != nil && e.sink != nil {
			if isSSBoss {
				e.sink.OnSSBossDead(*notifyDead)
			} else {
				e.sink.OnSRankDead(*notifyDead)
			}
		}
		return
	}

	// Mob is alive
	state.Status = "alive"
	state.ActiveActorID = ev.ActorID
	if prevStatus != "alive" || isNewActor {
		state.LastSpawnedAt = nowUnix
	}

	// Anti-kiting spawn-point snapping on first full-HP sighting of an ActorID
	isFullHP := ev.MaxHP > 0 && ev.CurrentHP >= ev.MaxHP
	if !isSSBoss && isFullHP && ev.ActorID != 0 && state.snappedActorID != ev.ActorID {
		if pt, ok := e.snapSpawnPointLocked(ev.ZoneID, ev.Coords.X, ev.Coords.Y); ok {
			state.LastPointID = pt.PointID
			state.snappedActorID = ev.ActorID
			if mob.Rank == seed.RankB || mob.Rank == seed.RankA {
				e.recordMappingEliminationLocked(ev.WorldID, ev.ZoneID, ev.InstanceID, pt.PointID, mob.Rank, ev.MobID, nowUnix)
			}
		}
	}

	if mob.Rank == seed.RankS || isSSBoss {
		if e.store != nil {
			_ = e.store.UpsertMobState(context.Background(), state.MobStateRecord)
		}
		if knownZone {
			mx, my := zone.WorldToMap(ev.Coords.X, ev.Coords.Y)
			notifyAlive = &SRankNotification{
				World:     world,
				Zone:      zone,
				Mob:       mob,
				Instance:  ev.InstanceID,
				ActorID:   ev.ActorID,
				CurrentHP: ev.CurrentHP,
				MaxHP:     ev.MaxHP,
				Players:   ev.Players,
				WorldX:    ev.Coords.X,
				WorldY:    ev.Coords.Y,
				MapX:      mx,
				MapY:      my,
				EventTime: now,
			}
		}
	}
	e.mu.Unlock()

	if notifyAlive != nil && e.sink != nil {
		if isSSBoss {
			e.sink.OnSSBossAlive(*notifyAlive)
		} else {
			e.sink.OnSRankAlive(*notifyAlive)
		}
	}
}

func (e *Engine) handleSSMinion(ev sonar.HuntEvent, world seed.World, zone seed.Zone, mob seed.HuntMob, now time.Time) {
	zik := zoneInstKey{ev.WorldID, ev.ZoneID, ev.InstanceID}
	mx, my := zone.WorldToMap(ev.Coords.X, ev.Coords.Y)

	var doSpawn, doDead bool

	e.mu.Lock()
	sess, ok := e.ssSessions[zik]
	if ok && now.Sub(sess.StartedAt) > e.cfg.SSSessionTimeout {
		delete(e.ssSessions, zik)
		ok = false
	}

	isDead := ev.CurrentHP <= 0 || (ev.MaxHP > 0 && ev.HPRatio() < e.cfg.LowHpKillRatio)
	if isDead {
		if !ok {
			sess = &ssSessionState{
				StartedAt:  now,
				DeadActors: make(map[uint64]time.Time),
			}
			e.ssSessions[zik] = sess
		}
		if ev.ActorID == 0 {
			doDead = true
		} else if _, alreadyDead := sess.DeadActors[ev.ActorID]; !alreadyDead {
			sess.DeadActors[ev.ActorID] = now
			doDead = true
		}
	} else {
		if !ok {
			sess = &ssSessionState{
				StartedAt:     now,
				NotifiedSpawn: true,
				DeadActors:    make(map[uint64]time.Time),
			}
			e.ssSessions[zik] = sess
			doSpawn = true
		} else if !sess.NotifiedSpawn {
			sess.NotifiedSpawn = true
			doSpawn = true
		}
	}
	e.mu.Unlock()

	if e.sink == nil {
		return
	}
	notif := SSMinionNotification{
		World:     world,
		Zone:      zone,
		Mob:       mob,
		Instance:  ev.InstanceID,
		ActorID:   ev.ActorID,
		MapX:      mx,
		MapY:      my,
		EventTime: now,
	}
	if doSpawn {
		e.sink.OnSSMinionSpawn(notif)
	} else if doDead {
		e.sink.OnSSMinionDead(notif)
	}
}

func (e *Engine) HandleFate(ev sonar.FateEvent) {
	fate, tracked := e.bundle.Fates[ev.FateID]
	if !tracked {
		return
	}
	world, knownWorld := e.bundle.Worlds[ev.WorldID]
	if !knownWorld {
		return
	}
	zoneID := ev.ZoneID
	if zoneID == 0 {
		zoneID = fate.TerritoryID
	}
	zone, knownZone := e.bundle.Zones[zoneID]
	if !knownZone {
		return
	}

	now := ev.ReceivedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowUnix := now.Unix()

	e.mu.Lock()
	obsKey := mobKey{ev.WorldID, ev.FateID, ev.InstanceID}
	prevObs, hadObs := e.lastFateObs[obsKey]
	statusOrProgressChanged := !hadObs || prevObs.Status != ev.Status || prevObs.Progress != ev.Progress || prevObs.StartTimeMs != ev.StartTimeMs || now.Sub(prevObs.ObservedAt) >= 30*time.Second
	if statusOrProgressChanged {
		e.lastFateObs[obsKey] = fateObservation{
			Status:      ev.Status,
			Progress:    ev.Progress,
			StartTimeMs: ev.StartTimeMs,
			ObservedAt:  now,
		}
	}

	// Always persist FATE status history so !senmurv / !orghana / !sansheya / !minhocao stays accurate,
	// even when the S-rank window is closed or before the window opens.
	streak := 0
	if e.store != nil {
		if statusOrProgressChanged {
			startSec := ev.StartTimeMs / 1000
			_ = e.store.RecordFateTransition(context.Background(), ev.FateID, ev.WorldID, ev.InstanceID, ev.Status, ev.Progress, startSec, nowUnix)
		}
		if _, st, err := e.store.GetRecentFateHistory(context.Background(), ev.FateID, ev.WorldID, ev.InstanceID, 5); err == nil {
			streak = st
		}
	}

	shouldNotify := false
	switch fate.Category {
	case "worldboss":
		shouldNotify = true
	case "srank":
		if sMob, ok := e.bundle.Mobs[fate.LinkedMobID]; ok {
			var rec *store.MobStateRecord
			if st, exists := e.mobs[mobKey{ev.WorldID, sMob.MobID, ev.InstanceID}]; exists {
				cp := st.MobStateRecord
				rec = &cp
			}
			maintAt := e.effectiveMaintUnixLocked(ev.WorldID)
			win := ComputeCycleWindow(sMob, rec, maintAt, now)
			switch win.Phase {
			case PhaseOpen, PhaseCapped:
				shouldNotify = true
			case PhaseUnknown:
				shouldNotify = e.cfg.NotifyFatesWhenWindowUnkown
			default:
				// PhaseAlive or PhaseCooldown -> window is closed! Do NOT delete timer, do NOT ping.
				shouldNotify = false
			}
		}
	}
	e.mu.Unlock()

	if !shouldNotify || e.sink == nil {
		return
	}

	mx, my := zone.WorldToMap(ev.Coords.X, ev.Coords.Y)
	e.sink.OnFateUpdate(FateNotification{
		World:       world,
		Zone:        zone,
		Fate:        fate,
		Instance:    ev.InstanceID,
		Status:      ev.Status,
		Progress:    ev.Progress,
		StartTimeMs: ev.StartTimeMs,
		DurationMs:  ev.DurationMs,
		MapX:        mx,
		MapY:        my,
		Streak:      streak,
		EventTime:   now,
	})
}

// SweepStale runs periodically (e.g. every 5s) to detect fast-melting S-ranks (< 50% HP with players
// present that stopped sending packets for 20s) and expire stale unobserved mobs (15m).
func (e *Engine) SweepStale(now time.Time) {
	now = now.UTC()
	nowUnix := now.Unix()

	var deadNotifs []struct {
		isSS  bool
		notif SRankNotification
	}
	var silentDeadEdits []SRankNotification

	e.mu.Lock()
	e.pruneUndoCacheLocked(now)
	for zik, sess := range e.ssSessions {
		if now.Sub(sess.StartedAt) > e.cfg.SSSessionTimeout {
			delete(e.ssSessions, zik)
		}
	}

	for _, state := range e.mobs {
		if state.Status != "alive" {
			continue
		}
		elapsed := time.Duration(nowUnix-state.LastSeenAt) * time.Second
		hpRatio := 1.0
		if state.MaxHP > 0 {
			hpRatio = float64(state.CurrentHP) / float64(state.MaxHP)
		}

		mob, knownMob := e.bundle.Mobs[state.MobID]
		if !knownMob {
			continue
		}

		// Fast-melt kill detection: mob was engaged (< 50% HP, players > 0) and vanished for >= 20s.
		if hpRatio < 0.50 && state.Players > 0 && elapsed >= e.cfg.CombatStaleTimeout {
			deadActor := state.ActiveActorID
			killedUnix := state.LastSeenAt
			if e.markDeadLocked(state, mob, killedUnix) && (mob.Rank == seed.RankS || mob.IsSSBoss()) {
				world, okW := e.bundle.Worlds[state.WorldID]
				zone, okZ := e.bundle.Zones[state.TerritoryID]
				if okW && okZ {
					mx, my := zone.WorldToMap(state.LastWorldX, state.LastWorldY)
					deadNotifs = append(deadNotifs, struct {
						isSS  bool
						notif SRankNotification
					}{
						isSS: mob.IsSSBoss(),
						notif: SRankNotification{
							World:     world,
							Zone:      zone,
							Mob:       mob,
							Instance:  state.InstanceID,
							ActorID:   deadActor,
							CurrentHP: 0,
							MaxHP:     state.MaxHP,
							Players:   state.Players,
							WorldX:    state.LastWorldX,
							WorldY:    state.LastWorldY,
							MapX:      mx,
							MapY:      my,
							EventTime: time.Unix(killedUnix, 0).UTC(),
						},
					})
				}
			}
			continue
		}

		// Unobserved alive expiry (15m without updates at high HP -> promote stashed Faloop death or Status = unknown).
		if elapsed >= e.cfg.AliveStaleTimeout {
			if mob.Rank == seed.RankS && state.pendingFaloopKillUnix > 0 &&
				(state.LastSpawnedAt == 0 || state.pendingFaloopKillUnix >= state.LastSpawnedAt-120) {
				deadActor := state.ActiveActorID
				lastWX, lastWY := state.LastWorldX, state.LastWorldY
				players := state.Players
				maxHP := state.MaxHP
				pendingKill := state.pendingFaloopKillUnix
				pendingPrev := state.pendingFaloopPrevUnix
				state.pendingFaloopKillUnix = 0
				state.pendingFaloopPrevUnix = 0

				e.applyFaloopDeathLocked(state, mob, pendingKill, pendingPrev, nowUnix)

				world, okW := e.bundle.Worlds[state.WorldID]
				zone, okZ := e.bundle.Zones[state.TerritoryID]
				if okW && okZ {
					mx, my := zone.WorldToMap(lastWX, lastWY)
					silentDeadEdits = append(silentDeadEdits, SRankNotification{
						World:     world,
						Zone:      zone,
						Mob:       mob,
						Instance:  state.InstanceID,
						ActorID:   deadActor,
						CurrentHP: 0,
						MaxHP:     maxHP,
						Players:   players,
						WorldX:    lastWX,
						WorldY:    lastWY,
						MapX:      mx,
						MapY:      my,
						EventTime: time.Unix(pendingKill, 0).UTC(),
					})
				}
				continue
			}

			state.Status = "unknown"
			state.ActiveActorID = 0
			state.pendingFaloopKillUnix = 0
			state.pendingFaloopPrevUnix = 0
			e.clearARankAliveFlagLocked(state)
			if (mob.Rank == seed.RankS || mob.IsSSBoss()) && e.store != nil {
				_ = e.store.UpsertMobState(context.Background(), state.MobStateRecord)
			}
		}
	}
	e.mu.Unlock()

	if e.sink != nil {
		for _, item := range deadNotifs {
			if item.isSS {
				e.sink.OnSSBossDead(item.notif)
			} else {
				e.sink.OnSRankDead(item.notif)
			}
		}
		for _, notif := range silentDeadEdits {
			e.sink.OnSRankSilentDeadEdit(notif)
		}
	}
}

func (e *Engine) markDeadLocked(state *liveMobState, mob seed.HuntMob, killedUnix int64) bool {
	if state.Status == "dead" && state.KillSource == KillSourceSonar && state.LastKilledAt > 0 && (killedUnix-state.LastKilledAt) < 15 {
		return false
	}

	state.Status = "dead"
	state.CurrentHP = 0
	state.LastKilledAt = killedUnix
	state.ActiveActorID = 0

	if mob.Rank == seed.RankS {
		state.KillSource = KillSourceSonar
		state.LastSonarKilledAt = killedUnix
		state.pendingFaloopKillUnix = 0
		state.pendingFaloopPrevUnix = 0
		delete(e.faloopUndoCache, mobKey{state.WorldID, state.MobID, state.InstanceID})

		if state.LastPointID == 0 {
			if pt, ok := e.snapSpawnPointLocked(state.TerritoryID, state.LastWorldX, state.LastWorldY); ok {
				state.LastPointID = pt.PointID
			}
		}
	}

	e.clearARankAliveFlagLocked(state)

	if mob.IsSSBoss() {
		delete(e.ssSessions, zoneInstKey{state.WorldID, state.TerritoryID, state.InstanceID})
		if e.store != nil {
			_ = e.store.UpsertMobState(context.Background(), state.MobStateRecord)
		}
		return true
	}

	if mob.Rank == seed.RankS {
		if e.store != nil {
			_ = e.store.UpsertMobState(context.Background(), state.MobStateRecord)
		}
		// Reset old B/A mapping for this zone/instance, then eliminate the spot where the S-rank just spawned.
		e.resetZoneMappingLocked(state.WorldID, state.TerritoryID, state.InstanceID, killedUnix)
		if state.LastPointID != 0 {
			e.recordMappingEliminationLocked(state.WorldID, state.TerritoryID, state.InstanceID, state.LastPointID, seed.RankS, state.MobID, killedUnix)
		}
	}
	return true
}

func (e *Engine) clearARankAliveFlagLocked(state *liveMobState) {
	if state.Rank != seed.RankA || state.LastPointID == 0 {
		return
	}
	mk := mappingKey{state.WorldID, state.TerritoryID, state.InstanceID, state.LastPointID}
	if node, ok := e.mapping[mk]; ok && node.IsARankAlive {
		node.IsARankAlive = false
		if e.store != nil {
			_ = e.store.UpsertMappingNode(context.Background(), *node)
		}
	}
}

func (e *Engine) recordMappingEliminationLocked(worldID uint16, territoryID uint32, instanceID uint8, pointID uint32, rank seed.Rank, mobID uint32, nowUnix int64) {
	zik := zoneInstKey{worldID, territoryID, instanceID}
	cycleStart, ok := e.cycleStarts[zik]
	if !ok || cycleStart <= 0 {
		cycleStart = e.effectiveCycleStartLocked(worldID, territoryID, instanceID, nowUnix)
		e.cycleStarts[zik] = cycleStart
	}

	mk := mappingKey{worldID, territoryID, instanceID, pointID}
	node := &store.MappingNodeRecord{
		WorldID:          worldID,
		TerritoryID:      territoryID,
		InstanceID:       instanceID,
		PointID:          pointID,
		CycleStartedAt:   cycleStart,
		EliminatedAt:     nowUnix,
		EliminatedByRank: rank,
		EliminatedByMob:  mobID,
		IsARankAlive:     rank == seed.RankA,
	}
	e.mapping[mk] = node
	if e.store != nil {
		_ = e.store.UpsertMappingNode(context.Background(), *node)
	}
}

func (e *Engine) resetZoneMappingLocked(worldID uint16, territoryID uint32, instanceID uint8, resetUnix int64) {
	e.cycleStarts[zoneInstKey{worldID, territoryID, instanceID}] = resetUnix
	for mk := range e.mapping {
		if mk.WorldID == worldID && mk.TerritoryID == territoryID && mk.InstanceID == instanceID {
			delete(e.mapping, mk)
		}
	}
	if e.store != nil {
		_ = e.store.ResetZoneMapping(context.Background(), worldID, territoryID, instanceID)
	}
}

func (e *Engine) effectiveMaintUnixLocked(worldID uint16) int64 {
	best := e.globalMaintAt
	if wm, ok := e.worldMaintAt[worldID]; ok && wm > best {
		best = wm
	}
	return best
}

func (e *Engine) effectiveCycleStartLocked(worldID uint16, territoryID uint32, instanceID uint8, fallback int64) int64 {
	best := e.effectiveMaintUnixLocked(worldID)
	if sMob, ok := e.bundle.SRankByZone[territoryID]; ok {
		if st, exists := e.mobs[mobKey{worldID, sMob.MobID, instanceID}]; exists && st.LastKilledAt > best {
			best = st.LastKilledAt
		}
	}
	if best <= 0 {
		return fallback
	}
	return best
}

func (e *Engine) snapSpawnPointLocked(territoryID uint32, worldX, worldY float64) (seed.SpawnPoint, bool) {
	points := e.bundle.PointsByZone[territoryID]
	if len(points) == 0 {
		return seed.SpawnPoint{}, false
	}
	maxDistSq := e.cfg.SnapRadiusWorld * e.cfg.SnapRadiusWorld
	bestDistSq := math.MaxFloat64
	var best seed.SpawnPoint
	found := false

	for _, pt := range points {
		dx := pt.WorldX - worldX
		dy := pt.WorldY - worldY
		d2 := dx*dx + dy*dy
		if d2 <= maxDistSq && d2 < bestDistSq {
			bestDistSq = d2
			best = pt
			found = true
		}
	}
	return best, found
}

// RecordMaintenance updates the maintenance end timestamp for global (region="", dcID=0, worldID=0),
// a region, a DC, or a single world, pruning pre-maintenance mapping nodes and shifting S-rank timers
// into post-maintenance cooldown automatically.
func (e *Engine) RecordMaintenance(region string, dcID uint16, worldID uint16, endedAt time.Time, note string) int {
	endedUnix := endedAt.UTC().Unix()
	scopeKey := "global"
	var affectedWorlds []uint16

	e.mu.Lock()
	switch {
	case worldID != 0:
		scopeKey = "world:" + itoaU16(worldID)
		e.worldMaintAt[worldID] = endedUnix
		affectedWorlds = []uint16{worldID}
	case dcID != 0:
		scopeKey = "dc:" + itoaU16(dcID)
		for wid, w := range e.bundle.Worlds {
			if w.DCID == dcID {
				e.worldMaintAt[wid] = endedUnix
				affectedWorlds = append(affectedWorlds, wid)
			}
		}
	case region != "":
		scopeKey = "region:" + region
		for wid, w := range e.bundle.Worlds {
			if w.Region == region {
				e.worldMaintAt[wid] = endedUnix
				affectedWorlds = append(affectedWorlds, wid)
			}
		}
	default:
		e.globalMaintAt = endedUnix
	}

	pruned := 0
	for mk, node := range e.mapping {
		if e.worldMatchesScopeLocked(mk.WorldID, region, dcID, worldID) && node.EliminatedAt < endedUnix {
			delete(e.mapping, mk)
			pruned++
		}
	}
	for zik, cur := range e.cycleStarts {
		if e.worldMatchesScopeLocked(zik.WorldID, region, dcID, worldID) && endedUnix > cur {
			e.cycleStarts[zik] = endedUnix
		}
	}
	e.mu.Unlock()

	if e.store != nil {
		_ = e.store.SaveMaintenance(context.Background(), store.MaintenanceRecord{
			ScopeKey: scopeKey,
			Region:   region,
			DCID:     dcID,
			WorldID:  worldID,
			EndedAt:  endedUnix,
			Note:     note,
		}, affectedWorlds)
	}
	return pruned
}

// FixZoneMapping deletes mapping nodes for (worldID, territoryID, instanceID) older than beforeEpoch
// (or all mapping nodes in that zone/instance when beforeEpoch <= 0).
func (e *Engine) FixZoneMapping(worldID uint16, territoryID uint32, instanceID uint8, beforeEpoch int64) int {
	removed := 0
	e.mu.Lock()
	for mk, node := range e.mapping {
		if mk.WorldID == worldID && mk.TerritoryID == territoryID && mk.InstanceID == instanceID {
			if beforeEpoch <= 0 || node.EliminatedAt < beforeEpoch {
				delete(e.mapping, mk)
				removed++
			}
		}
	}
	e.mu.Unlock()

	if e.store != nil {
		_, _ = e.store.DeleteMappingBefore(context.Background(), worldID, territoryID, instanceID, beforeEpoch)
	}
	return removed
}

func (e *Engine) GetZoneMapSnapshot(worldID uint16, territoryID uint32, instanceID uint8, now time.Time) (ZoneMapSnapshot, bool) {
	world, okW := e.bundle.Worlds[worldID]
	zone, okZ := e.bundle.Zones[territoryID]
	mob, okM := e.bundle.SRankByZone[territoryID]
	if !okW || !okZ || !okM {
		return ZoneMapSnapshot{}, false
	}

	allPts := e.bundle.PointsByZone[territoryID]
	pts := make([]seed.SpawnPoint, 0, len(allPts))
	for _, pt := range allPts {
		if (pt.AllowedRanks & 4) != 0 {
			pts = append(pts, pt)
		}
	}
	if len(pts) == 0 {
		pts = append(pts, allPts...)
	}

	e.mu.RLock()
	elim := make(map[uint32]store.MappingNodeRecord)
	for _, pt := range pts {
		if node, ok := e.mapping[mappingKey{worldID, territoryID, instanceID, pt.PointID}]; ok {
			elim[pt.PointID] = *node
		}
	}
	var mobRec *store.MobStateRecord
	if st, ok := e.mobs[mobKey{worldID, mob.MobID, instanceID}]; ok {
		cp := st.MobStateRecord
		mobRec = &cp
	}
	maintUnix := e.effectiveMaintUnixLocked(worldID)
	e.mu.RUnlock()

	remaining := make([]seed.SpawnPoint, 0, len(pts))
	for _, pt := range pts {
		if _, cleared := elim[pt.PointID]; !cleared {
			remaining = append(remaining, pt)
		}
	}

	return ZoneMapSnapshot{
		World:           world,
		Zone:            zone,
		Mob:             mob,
		Instance:        instanceID,
		Points:          pts,
		Aetherytes:      e.bundle.AetherytesByZone[territoryID],
		Eliminated:      elim,
		MobState:        mobRec,
		Window:          ComputeCycleWindow(mob, mobRec, maintUnix, now),
		RemainingPoints: remaining,
	}, true
}

// ActiveInstancesForZone returns sorted active instance IDs observed for a zone on a world (e.g. [1, 2, 3]).
func (e *Engine) ActiveInstancesForZone(worldID uint16, territoryID uint32) []uint8 {
	seen := make(map[uint8]struct{})
	e.mu.RLock()
	for mk := range e.mapping {
		if mk.WorldID == worldID && mk.TerritoryID == territoryID && mk.InstanceID > 0 {
			seen[mk.InstanceID] = struct{}{}
		}
	}
	if mob, ok := e.bundle.SRankByZone[territoryID]; ok {
		for k := range e.mobs {
			if k.WorldID == worldID && k.MobID == mob.MobID && k.InstanceID > 0 {
				seen[k.InstanceID] = struct{}{}
			}
		}
	}
	e.mu.RUnlock()

	out := make([]uint8, 0, len(seen))
	for inst := range seen {
		out = append(out, inst)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (e *Engine) GetFateHistory(ctx context.Context, fateID uint32, worldID uint16, instanceID uint8, limit int) ([]store.FateHistoryRecord, int, CycleWindow, error) {
	var win CycleWindow
	if fate, ok := e.bundle.Fates[fateID]; ok && fate.LinkedMobID != 0 {
		if sMob, okM := e.bundle.Mobs[fate.LinkedMobID]; okM {
			e.mu.RLock()
			var rec *store.MobStateRecord
			if st, exists := e.mobs[mobKey{worldID, sMob.MobID, instanceID}]; exists {
				cp := st.MobStateRecord
				rec = &cp
			}
			maintUnix := e.effectiveMaintUnixLocked(worldID)
			e.mu.RUnlock()
			win = ComputeCycleWindow(sMob, rec, maintUnix, time.Now().UTC())
		}
	}
	if e.store == nil {
		return nil, 0, win, nil
	}
	recs, streak, err := e.store.GetRecentFateHistory(ctx, fateID, worldID, instanceID, limit)
	return recs, streak, win, err
}

func ComputeCycleWindow(mob seed.HuntMob, state *store.MobStateRecord, maintUnix int64, now time.Time) CycleWindow {
	now = now.UTC()
	if state != nil && state.Status == "alive" {
		return CycleWindow{
			Phase:       PhaseAlive,
			ProgressPct: 100,
		}
	}

	var startUnix int64
	isPostMaint := false
	if state != nil && state.LastKilledAt > 0 {
		startUnix = state.LastKilledAt
	}
	if maintUnix > 0 && maintUnix > startUnix {
		startUnix = maintUnix
		isPostMaint = true
	}
	if startUnix <= 0 {
		return CycleWindow{Phase: PhaseUnknown}
	}

	startAt := time.Unix(startUnix, 0).UTC()
	minSec := mob.NormalMinSec
	maxSec := mob.NormalMaxSec
	if isPostMaint {
		minSec = mob.MaintMinSec
		maxSec = mob.MaintMaxSec
	}
	if minSec <= 0 || maxSec <= minSec {
		return CycleWindow{Phase: PhaseUnknown, IsPostMaint: isPostMaint, CycleStartAt: &startAt}
	}

	minOpen := startAt.Add(time.Duration(minSec) * time.Second)
	maxOpen := startAt.Add(time.Duration(maxSec) * time.Second)
	elapsed := now.Sub(startAt).Seconds()

	switch {
	case elapsed < float64(minSec):
		return CycleWindow{
			Phase:        PhaseCooldown,
			IsPostMaint:  isPostMaint,
			CycleStartAt: &startAt,
			MinOpenAt:    &minOpen,
			MaxOpenAt:    &maxOpen,
			ProgressPct:  clampPct((elapsed / float64(minSec)) * 100.0),
		}
	case elapsed < float64(maxSec):
		return CycleWindow{
			Phase:        PhaseOpen,
			IsPostMaint:  isPostMaint,
			CycleStartAt: &startAt,
			MinOpenAt:    &minOpen,
			MaxOpenAt:    &maxOpen,
			ProgressPct:  clampPct(((elapsed - float64(minSec)) / float64(maxSec-minSec)) * 100.0),
		}
	default:
		return CycleWindow{
			Phase:        PhaseCapped,
			IsPostMaint:  isPostMaint,
			CycleStartAt: &startAt,
			MinOpenAt:    &minOpen,
			MaxOpenAt:    &maxOpen,
			ProgressPct:  100.0,
		}
	}
}

func (e *Engine) worldMatchesScopeLocked(wid uint16, region string, dcID uint16, worldID uint16) bool {
	if worldID != 0 {
		return wid == worldID
	}
	if dcID != 0 {
		w, ok := e.bundle.Worlds[wid]
		return ok && w.DCID == dcID
	}
	if region != "" {
		w, ok := e.bundle.Worlds[wid]
		return ok && w.Region == region
	}
	return true
}

func clampPct(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return math.Round(v*10) / 10
}

func itoaU16(v uint16) string {
	if v == 0 {
		return "0"
	}
	var buf [6]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
