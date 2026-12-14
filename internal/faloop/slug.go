package faloop

import (
	"strings"

	"github.com/ssoe/HoneyHunts/internal/seed"
)

// All 11 active FFXIV Data Center slugs polled on startup/reconnect catch-up sync.
var DataCenterSlugs = []string{
	"elemental",
	"gaia",
	"mana",
	"meteor",
	"aether",
	"primal",
	"crystal",
	"dynamis",
	"chaos",
	"light",
	"materia",
}

// Lookup maps Faloop slug identifiers to HuntMe S-rank mobs and active worlds.
type Lookup struct {
	mobBySlug   map[string]seed.HuntMob
	worldBySlug map[string]seed.World
}

// NewLookup builds 1-to-1 slug lookup maps from *seed.Bundle.
// Only Rank S mobs are indexed (SS bosses, SS minions, A, and B ranks are excluded).
func NewLookup(bundle *seed.Bundle) *Lookup {
	mobs := make(map[string]seed.HuntMob, 64)
	worlds := make(map[string]seed.World, 96)
	if bundle != nil {
		for _, m := range bundle.Mobs {
			if m.Rank != seed.RankS {
				continue
			}
			slug := Slugify(m.Name)
			if slug != "" {
				mobs[slug] = m
			}
		}
		for _, w := range bundle.Worlds {
			slug := Slugify(w.Name)
			if slug != "" {
				worlds[slug] = w
			}
		}
	}

	return &Lookup{
		mobBySlug:   mobs,
		worldBySlug: worlds,
	}
}

func (l *Lookup) Mob(slug string) (seed.HuntMob, bool) {
	if l == nil {
		return seed.HuntMob{}, false
	}
	m, ok := l.mobBySlug[strings.ToLower(strings.TrimSpace(slug))]
	return m, ok
}

func (l *Lookup) World(slug string) (seed.World, bool) {
	if l == nil {
		return seed.World{}, false
	}
	w, ok := l.worldBySlug[strings.ToLower(strings.TrimSpace(slug))]
	return w, ok
}

func (l *Lookup) MobCount() int {
	if l == nil {
		return 0
	}
	return len(l.mobBySlug)
}

func (l *Lookup) WorldCount() int {
	if l == nil {
		return 0
	}
	return len(l.worldBySlug)
}

// Slugify matches Faloop's identifier convention 1-to-1 across all 47 S-ranks and 85 active worlds:
//
//	"Thousand-cast Theda" -> "thousand_cast_theda"
//	"Croque-mitaine"      -> "croque_mitaine"
//	"Narrow-rift"         -> "narrow_rift"
func Slugify(name string) string {
	s := strings.ToLower(strings.ReplaceAll(name, "'", ""))
	var b strings.Builder
	prevUnderscore := true // trims leading underscores
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevUnderscore = false
		} else if !prevUnderscore {
			b.WriteByte('_')
			prevUnderscore = true
		}
	}
	return strings.TrimSuffix(b.String(), "_")
}
