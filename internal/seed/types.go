package seed

import "math"

type Rank string

const (
	RankB  Rank = "B"
	RankA  Rank = "A"
	RankS  Rank = "S"
	RankSS Rank = "SS"
)

type DataCenter struct {
	DCID   uint16 `json:"dcId"`
	Name   string `json:"name"`
	Region string `json:"region"`
}

type World struct {
	WorldID uint16 `json:"worldId"`
	Name    string `json:"name"`
	DCID    uint16 `json:"dcId"`
	Region  string `json:"region"`
}

type Zone struct {
	TerritoryID   uint32 `json:"territoryId"`
	MapID         uint32 `json:"mapId"`
	Name          string `json:"name"`
	Expansion     uint8  `json:"expansion"`
	SizeFactor    uint16 `json:"sizeFactor"`
	OffsetX       int16  `json:"offsetX"`
	OffsetY       int16  `json:"offsetY"`
	MapPath       string `json:"mapPath"`
	WeatherRateID uint32 `json:"weatherRateId"`
}

// WorldToMap converts Sonar's world X/Y coordinates into exact FFXIV 2D map coordinates (e.g., 1.0 - 41.9 / 43.1).
func (z Zone) WorldToMap(worldX, worldY float64) (float64, float64) {
	sf := float64(z.SizeFactor)
	if sf <= 0 {
		sf = 100.0
	}
	c := sf / 100.0
	mx := (41.0/c)*(((worldX+float64(z.OffsetX))*c+1024.0)/2048.0) + 1.0
	my := (41.0/c)*(((worldY+float64(z.OffsetY))*c+1024.0)/2048.0) + 1.0
	return math.Round(mx*10) / 10, math.Round(my*10) / 10
}

// WorldToPixel converts Sonar's world X/Y coordinates into exact pixel coordinates on a 2048x2048 map texture.
func (z Zone) WorldToPixel(worldX, worldY float64) (float64, float64) {
	sf := float64(z.SizeFactor)
	if sf <= 0 {
		sf = 100.0
	}
	c := sf / 100.0
	px := (worldX+float64(z.OffsetX))*c + 1024.0
	py := (worldY+float64(z.OffsetY))*c + 1024.0
	return px, py
}

type HuntMob struct {
	MobID                 uint32   `json:"mobId"`
	NotoriousMonsterID    uint32   `json:"notoriousMonsterId,omitempty"`
	Name                  string   `json:"name"`
	Rank                  Rank     `json:"rank"`
	Expansion             uint8    `json:"expansion"`
	TerritoryID           uint32   `json:"territoryId"`
	MapID                 uint32   `json:"mapId"`
	NormalMinSec          int64    `json:"normalMinSec"`
	NormalMaxSec          int64    `json:"normalMaxSec"`
	MaintMinSec           int64    `json:"maintMinSec"`
	MaintMaxSec           int64    `json:"maintMaxSec"`
	SpawnConditionSummary string   `json:"spawnConditionSummary"`
	SpawnTips             []string `json:"spawnTips,omitempty"`
	TriggerType           string   `json:"triggerType"`
}

// IsSSMinion returns true for Forgiven Gossip (8916), Ker Shroud (10616), and Crystal Incarnation (13407).
func (m HuntMob) IsSSMinion() bool {
	return m.MobID == 8916 || m.MobID == 10616 || m.MobID == 13407
}

// IsSSBoss returns true for Forgiven Rebellion (8915), Ker (10615), and Arch Aethereater (13406).
func (m HuntMob) IsSSBoss() bool {
	return m.MobID == 8915 || m.MobID == 10615 || m.MobID == 13406
}

type SpawnPoint struct {
	PointID      uint32  `json:"pointId"`
	TerritoryID  uint32  `json:"territoryId"`
	MapID        uint32  `json:"mapId"`
	WorldX       float64 `json:"worldX"`
	WorldY       float64 `json:"worldY"`
	MapX         float64 `json:"mapX"`
	MapY         float64 `json:"mapY"`
	AllowedRanks uint8   `json:"allowedRanks"` // bitmask: 1=B, 2=A, 4=S
	IsNonBPoint  bool    `json:"isNonBPoint"`
}

type Aetheryte struct {
	TerritoryID uint32  `json:"territoryId"`
	AetheryteID uint32  `json:"aetheryteId"`
	Name        string  `json:"name"`
	PixelX      int     `json:"pixelX"`
	PixelY      int     `json:"pixelY"`
	MapX        float64 `json:"mapX"`
	MapY        float64 `json:"mapY"`
}

type TrackedFate struct {
	FateID         uint32 `json:"fateId"`
	Name           string `json:"name"`
	Title          string `json:"title"`
	Command        string `json:"command"`
	Category       string `json:"category"` // "srank" | "worldboss"
	LinkedMobID    uint32 `json:"linkedMobId"`
	TerritoryID    uint32 `json:"territoryId"`
	StreakRequired int    `json:"streakRequired"`
}

// FateStatusLabel maps Sonar's integer FATE Status code to a human-readable string.
func FateStatusLabel(code int) string {
	switch code {
	case 1:
		return "Preparation: Talk to NPC to start"
	case 2:
		return "Running"
	case 3:
		return "Completed"
	case 4:
		return "FATE FAILED"
	default:
		return "Active"
	}
}
