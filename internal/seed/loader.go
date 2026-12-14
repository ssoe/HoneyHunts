package seed

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type Bundle struct {
	DataCenters      []DataCenter
	DCByID           map[uint16]DataCenter
	Worlds           map[uint16]World
	WorldList        []World
	Zones            map[uint32]Zone
	ZoneList         []Zone
	Mobs             map[uint32]HuntMob
	SRankByZone      map[uint32]HuntMob
	SRankList        []HuntMob
	PointsByZone     map[uint32][]SpawnPoint
	AetherytesByZone map[uint32][]Aetheryte
	Fates            map[uint32]TrackedFate
	FateList         []TrackedFate
	FateByCommand    map[string]TrackedFate
}

type worldsFile struct {
	DataCenters []DataCenter `json:"datacenters"`
	Worlds      []World      `json:"worlds"`
}

func Load(dir string) (*Bundle, error) {
	var wf worldsFile
	if err := readJSON(filepath.Join(dir, "worlds.json"), &wf); err != nil {
		return nil, fmt.Errorf("worlds.json: %w", err)
	}

	var zones []Zone
	if err := readJSON(filepath.Join(dir, "zones.json"), &zones); err != nil {
		return nil, fmt.Errorf("zones.json: %w", err)
	}

	var mobs []HuntMob
	if err := readJSON(filepath.Join(dir, "mobs.json"), &mobs); err != nil {
		return nil, fmt.Errorf("mobs.json: %w", err)
	}

	var points []SpawnPoint
	if err := readJSON(filepath.Join(dir, "spawn_points.json"), &points); err != nil {
		return nil, fmt.Errorf("spawn_points.json: %w", err)
	}

	var aetherytes []Aetheryte
	_ = readJSON(filepath.Join(dir, "aetherytes.json"), &aetherytes)

	var fates []TrackedFate
	if err := readJSON(filepath.Join(dir, "fates.json"), &fates); err != nil {
		fates = defaultTrackedFates()
	}

	b := &Bundle{
		DataCenters:      wf.DataCenters,
		DCByID:           make(map[uint16]DataCenter, len(wf.DataCenters)),
		Worlds:           make(map[uint16]World, len(wf.Worlds)),
		WorldList:        make([]World, 0, len(wf.Worlds)),
		Zones:            make(map[uint32]Zone, len(zones)),
		ZoneList:         zones,
		Mobs:             make(map[uint32]HuntMob, len(mobs)),
		SRankByZone:      make(map[uint32]HuntMob, 48),
		SRankList:        make([]HuntMob, 0, 48),
		PointsByZone:     make(map[uint32][]SpawnPoint, len(zones)),
		AetherytesByZone: make(map[uint32][]Aetheryte, len(zones)),
		Fates:            make(map[uint32]TrackedFate, len(fates)),
		FateList:         fates,
		FateByCommand:    make(map[string]TrackedFate, len(fates)),
	}

	for _, dc := range wf.DataCenters {
		b.DCByID[dc.DCID] = dc
	}
	for _, w := range wf.Worlds {
		b.Worlds[w.WorldID] = w
		b.WorldList = append(b.WorldList, w)
	}
	sort.Slice(b.WorldList, func(i, j int) bool {
		pi, pj := regionPriority(b.WorldList[i].Region), regionPriority(b.WorldList[j].Region)
		if pi != pj {
			return pi < pj
		}
		return b.WorldList[i].Name < b.WorldList[j].Name
	})

	for _, z := range zones {
		b.Zones[z.TerritoryID] = z
	}
	sort.Slice(b.ZoneList, func(i, j int) bool {
		if b.ZoneList[i].Expansion != b.ZoneList[j].Expansion {
			return b.ZoneList[i].Expansion > b.ZoneList[j].Expansion
		}
		return b.ZoneList[i].Name < b.ZoneList[j].Name
	})

	for _, m := range mobs {
		b.Mobs[m.MobID] = m
		if m.Rank == RankS && m.TerritoryID != 0 {
			b.SRankByZone[m.TerritoryID] = m
			b.SRankList = append(b.SRankList, m)
		}
	}
	sort.Slice(b.SRankList, func(i, j int) bool {
		if b.SRankList[i].Expansion != b.SRankList[j].Expansion {
			return b.SRankList[i].Expansion > b.SRankList[j].Expansion
		}
		return b.SRankList[i].Name < b.SRankList[j].Name
	})

	for _, pt := range points {
		b.PointsByZone[pt.TerritoryID] = append(b.PointsByZone[pt.TerritoryID], pt)
	}
	for _, a := range aetherytes {
		b.AetherytesByZone[a.TerritoryID] = append(b.AetherytesByZone[a.TerritoryID], a)
	}
	for _, f := range fates {
		b.Fates[f.FateID] = f
		if f.Command != "" {
			b.FateByCommand[strings.ToLower(f.Command)] = f
		}
	}
	return b, nil
}

func regionPriority(region string) int {
	switch region {
	case "EU":
		return 0
	case "OCE":
		return 1
	case "NA":
		return 2
	case "JP":
		return 3
	default:
		return 4
	}
}

// MatchWorld resolves a case-insensitive exact, prefix, or substring match on World name
// (prioritizing EU/OCE worlds when equally matched).
func (b *Bundle) MatchWorld(query string) (World, bool) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return World{}, false
	}

	type candidate struct {
		world World
		tier  int // 0=exact, 1=prefix, 2=substring
	}
	var matches []candidate
	for _, w := range b.WorldList {
		wl := strings.ToLower(w.Name)
		switch {
		case wl == q:
			return w, true
		case strings.HasPrefix(wl, q):
			matches = append(matches, candidate{w, 1})
		case strings.Contains(wl, q):
			matches = append(matches, candidate{w, 2})
		}
	}
	if len(matches) == 0 {
		return World{}, false
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].tier != matches[j].tier {
			return matches[i].tier < matches[j].tier
		}
		pi, pj := regionPriority(matches[i].world.Region), regionPriority(matches[j].world.Region)
		if pi != pj {
			return pi < pj
		}
		if len(matches[i].world.Name) != len(matches[j].world.Name) {
			return len(matches[i].world.Name) < len(matches[j].world.Name)
		}
		return matches[i].world.Name < matches[j].world.Name
	})
	return matches[0].world, true
}

// MatchSRankOrZone resolves a user query (e.g. "garlok", "sansheya", "shaaloani", "middle la noscea")
// to the corresponding S-Rank HuntMob and Zone.
func (b *Bundle) MatchSRankOrZone(query string) (HuntMob, Zone, bool) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return HuntMob{}, Zone{}, false
	}

	type candidate struct {
		mob  HuntMob
		zone Zone
		tier int // 0=exact mob, 1=exact zone, 2=prefix mob (or without "the "), 3=word/substring mob, 4=prefix/substring zone
		slen int
	}
	var matches []candidate
	for _, m := range b.SRankList {
		z, ok := b.Zones[m.TerritoryID]
		if !ok {
			continue
		}
		ml := strings.ToLower(m.Name)
		mlTrimThe := strings.TrimPrefix(ml, "the ")
		zl := strings.ToLower(z.Name)

		switch {
		case ml == q || mlTrimThe == q:
			return m, z, true
		case zl == q:
			matches = append(matches, candidate{m, z, 1, len(zl)})
		case strings.HasPrefix(ml, q) || strings.HasPrefix(mlTrimThe, q):
			matches = append(matches, candidate{m, z, 2, len(ml)})
		case strings.Contains(ml, q):
			matches = append(matches, candidate{m, z, 3, len(ml)})
		case strings.HasPrefix(zl, q) || strings.Contains(zl, q):
			matches = append(matches, candidate{m, z, 4, len(zl)})
		}
	}
	if len(matches) == 0 {
		return HuntMob{}, Zone{}, false
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].tier != matches[j].tier {
			return matches[i].tier < matches[j].tier
		}
		if matches[i].slen != matches[j].slen {
			return matches[i].slen < matches[j].slen
		}
		return matches[i].mob.Name < matches[j].mob.Name
	})
	return matches[0].mob, matches[0].zone, true
}

// MatchFate resolves a FATE by command alias ("senmurv", "orghana", "sansheya", "minhocao", "serpent", "mascot") or FATE name.
func (b *Bundle) MatchFate(query string) (TrackedFate, bool) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return TrackedFate{}, false
	}
	if f, ok := b.FateByCommand[q]; ok {
		return f, true
	}
	for _, f := range b.FateList {
		cl := strings.ToLower(f.Command)
		nl := strings.ToLower(f.Name)
		tl := strings.ToLower(f.Title)
		if strings.HasPrefix(cl, q) || strings.Contains(nl, q) || strings.Contains(tl, q) {
			return f, true
		}
	}
	return TrackedFate{}, false
}

func readJSON(path string, dst any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

func defaultTrackedFates() []TrackedFate {
	return []TrackedFate{
		{FateID: 556, Name: "Core Blimey", Title: "Minhocao Fate - Core Blimey", Command: "minhocao", Category: "srank", LinkedMobID: 2961, TerritoryID: 147, StreakRequired: 0},
		{FateID: 831, Name: "Cerf's Up", Title: "Senmurv Fate - Cerf's Up", Command: "senmurv", Category: "srank", LinkedMobID: 4375, TerritoryID: 398, StreakRequired: 5},
		{FateID: 1259, Name: "Not Just a Tribute", Title: "Orghana Fate - Not Just a Tribute", Command: "orghana", Category: "srank", LinkedMobID: 5986, TerritoryID: 622, StreakRequired: 1},
		{FateID: 1862, Name: "You Are What You Drink", Title: "Sansheya Fate - You Are What You Drink", Command: "sansheya", Category: "srank", LinkedMobID: 13399, TerritoryID: 1190, StreakRequired: 3},
		{FateID: 1871, Name: "The Serpentlord Seethes", Title: "Ttokrrone Fate - The Serpentlord Seethes", Command: "serpent", Category: "worldboss", LinkedMobID: 0, TerritoryID: 1190, StreakRequired: 0},
		{FateID: 1922, Name: "Mascot Murder", Title: "Mica the Magical Mu Fate - Mascot Murder", Command: "mascot", Category: "worldboss", LinkedMobID: 0, TerritoryID: 1192, StreakRequired: 0},
	}
}
