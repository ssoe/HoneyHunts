package sonar

import (
	"encoding/json"
	"errors"
	"time"
)

var ErrIgnoredEvent = errors.New("ignored unknown sonar event")

type Coords struct {
	X float64 `json:"X"`
	Y float64 `json:"Y"`
	Z float64 `json:"Z"`
}

type HuntEvent struct {
	ActorID    uint64    `json:"ActorId"`
	CurrentHP  int64     `json:"CurrentHp"`
	MaxHP      int64     `json:"MaxHp"`
	Players    int       `json:"Players"`
	Type       string    `json:"Type"`
	Key        string    `json:"Key"`
	MobID      uint32    `json:"Id"`
	Coords     Coords    `json:"Coords"`
	WorldID    uint16    `json:"WorldId"`
	ZoneID     uint32    `json:"ZoneId"`
	InstanceID uint8     `json:"InstanceId"`
	ReceivedAt time.Time `json:"-"`
}

func (e HuntEvent) HPRatio() float64 {
	if e.MaxHP <= 0 || e.CurrentHP <= 0 {
		return 0
	}
	r := float64(e.CurrentHP) / float64(e.MaxHP)
	if r > 1.0 {
		return 1.0
	}
	return r
}

type FateEvent struct {
	FateID      uint32    `json:"Id"`
	WorldID     uint16    `json:"WorldId"`
	ZoneID      uint32    `json:"ZoneId"`
	InstanceID  uint8     `json:"InstanceId"`
	Progress    int       `json:"Progress"`
	Status      int       `json:"Status"`      // 1=Prep, 2=Running, 3=Completed, 4=Failed
	StartTimeMs int64     `json:"StartTime"`   // Unix ms (0 while Status==1 waiting for NPC)
	DurationMs  int64     `json:"Duration"`    // Duration in ms
	Players     int       `json:"Players"`
	Bonus       bool      `json:"Bonus"`
	Type        string    `json:"Type"`
	Key         string    `json:"Key"`
	Coords      Coords    `json:"Coords"`
	ReceivedAt  time.Time `json:"-"`
}

type Packet struct {
	Type string
	Hunt *HuntEvent
	Fate *FateEvent
}

type envelope struct {
	Type string `json:"Type"`
}

func ParsePacket(raw []byte, receivedAt time.Time) (Packet, error) {
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return Packet{}, err
	}
	ts := receivedAt.UTC()
	switch env.Type {
	case "Hunt":
		var h HuntEvent
		if err := json.Unmarshal(raw, &h); err != nil {
			return Packet{}, err
		}
		h.ReceivedAt = ts
		return Packet{Type: "Hunt", Hunt: &h}, nil
	case "Fate":
		var f FateEvent
		if err := json.Unmarshal(raw, &f); err != nil {
			return Packet{}, err
		}
		f.ReceivedAt = ts
		return Packet{Type: "Fate", Fate: &f}, nil
	default:
		return Packet{}, ErrIgnoredEvent
	}
}
