package notifier

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ssoe/HoneyHunts/internal/config"
	"github.com/ssoe/HoneyHunts/internal/engine"
	"github.com/ssoe/HoneyHunts/internal/seed"
	"github.com/ssoe/HoneyHunts/internal/store"
)

const (
	colorGold   = 0xE1E100
	colorDead   = 0xF04C5C
	colorPurple = 0x633ADA
	colorGreen  = 0x22C55E
)

type embedField struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline"`
}

type embedImage struct {
	URL string `json:"url"`
}

type discordEmbed struct {
	Title  string       `json:"title,omitempty"`
	Color  int          `json:"color,omitempty"`
	Fields []embedField `json:"fields,omitempty"`
	Image  *embedImage  `json:"image,omitempty"`
}

type allowedMentions struct {
	Parse []string `json:"parse"`
}

type webhookPayload struct {
	Content         string           `json:"content,omitempty"`
	Embeds          []discordEmbed   `json:"embeds,omitempty"`
	AllowedMentions *allowedMentions `json:"allowed_mentions,omitempty"`
}

type webhookResponse struct {
	ID string `json:"id"`
}

type rateLimitResponse struct {
	RetryAfter float64 `json:"retry_after"`
}

type activeHuntMsg struct {
	WebhookURL  string
	MessageID   string
	FirstSeenAt int64
	MapURL      string
	LastHP      int64
	LastPlayers int
	LastEditAt  time.Time
}

type activeFateMsg struct {
	WebhookURL   string
	MessageID    string
	FirstSeenAt  int64
	MapURL       string
	LastProgress int
	LastStatus   int
	LastEditAt   time.Time
}

type WebhookNotifier struct {
	cfg    config.Config
	store  *store.SQLiteStore
	logger *slog.Logger
	client *http.Client

	mu       sync.Mutex
	huntMsgs map[string]*activeHuntMsg // key: world_mob_inst_actor
	ssMsgs   map[string]*activeHuntMsg // key: world_zone_inst
	fateMsgs map[string]*activeFateMsg // key: world_fate_inst

	workCh chan func(context.Context)
	wg     sync.WaitGroup
}

func NewWebhookNotifier(cfg config.Config, st *store.SQLiteStore, logger *slog.Logger) *WebhookNotifier {
	return &WebhookNotifier{
		cfg:      cfg,
		store:    st,
		logger:   logger,
		client:   &http.Client{Timeout: 12 * time.Second},
		huntMsgs: make(map[string]*activeHuntMsg),
		ssMsgs:   make(map[string]*activeHuntMsg),
		fateMsgs: make(map[string]*activeFateMsg),
		workCh:   make(chan func(context.Context), 1024),
	}
}

func (n *WebhookNotifier) Hydrate(ctx context.Context) error {
	if n.store == nil {
		return nil
	}
	recs, err := n.store.LoadActiveMessages(ctx)
	if err != nil {
		return err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, r := range recs {
		switch r.Kind {
		case "srank":
			n.huntMsgs[r.EntityKey] = &activeHuntMsg{
				WebhookURL:  r.WebhookURL,
				MessageID:   r.MessageID,
				FirstSeenAt: r.FirstSeenAt,
				MapURL:      r.MapURL,
				LastHP:      r.LastHP,
				LastPlayers: r.LastPlayers,
			}
		case "ssminion":
			n.ssMsgs[r.EntityKey] = &activeHuntMsg{
				WebhookURL:  r.WebhookURL,
				MessageID:   r.MessageID,
				FirstSeenAt: r.FirstSeenAt,
				MapURL:      r.MapURL,
			}
		case "fate":
			n.fateMsgs[r.EntityKey] = &activeFateMsg{
				WebhookURL:   r.WebhookURL,
				MessageID:    r.MessageID,
				FirstSeenAt:  r.FirstSeenAt,
				MapURL:       r.MapURL,
				LastProgress: r.LastProgress,
				LastStatus:   r.LastStatus,
			}
		}
	}
	return nil
}

func (n *WebhookNotifier) Start(ctx context.Context) {
	// Single FIFO worker guarantees strict per-entity ordering (e.g. initial POST always
	// completes and populates MessageID before any subsequent edit or rapid death PATCH runs).
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case job, ok := <-n.workCh:
				if !ok {
					return
				}
				job(ctx)
			}
		}
	}()
}

func (n *WebhookNotifier) Close() {
	close(n.workCh)
	n.wg.Wait()
}

func (n *WebhookNotifier) enqueue(fn func(context.Context)) {
	select {
	case n.workCh <- fn:
	default:
		n.logger.Warn("webhook queue full; dropping update")
	}
}

// Engine NotificationSink implementation

func (n *WebhookNotifier) OnSRankAlive(ev engine.SRankNotification) {
	n.handleHuntAlive(ev, false)
}

func (n *WebhookNotifier) OnSRankDead(ev engine.SRankNotification) {
	n.handleHuntDead(ev, false)
}

// OnSRankSilentDeadEdit edits an already-posted yellow Sonar spawn embed in-place to red strikethrough
// when a 15m stale active S-rank promotes a stashed Faloop backup death. Never posts a new message or ping.
func (n *WebhookNotifier) OnSRankSilentDeadEdit(ev engine.SRankNotification) {
	route, ok := n.cfg.RoutesByDC[ev.World.DCID]
	if !ok || route.SRankWebhookURL == "" {
		return
	}

	entityKey := huntEntityKey(ev.World.WorldID, ev.Mob.MobID, ev.Instance, ev.ActorID)

	n.mu.Lock()
	existing, exists := n.huntMsgs[entityKey]
	if !exists {
		prefix := fmt.Sprintf("%d_%d_%d_", ev.World.WorldID, ev.Mob.MobID, ev.Instance)
		for k, v := range n.huntMsgs {
			if strings.HasPrefix(k, prefix) {
				entityKey = k
				existing = v
				exists = true
				break
			}
		}
	}
	if !exists {
		n.mu.Unlock()
		return
	}
	delete(n.huntMsgs, entityKey)
	n.mu.Unlock()

	n.enqueue(func(ctx context.Context) {
		n.mu.Lock()
		msgID := existing.MessageID
		firstSeen := existing.FirstSeenAt
		whURL := existing.WebhookURL
		n.mu.Unlock()
		if msgID != "" {
			deadPayload := buildHuntDeadEditPayload(route, ev, firstSeen)
			_, _ = n.editWebhookMessage(ctx, whURL, msgID, deadPayload)
		}
		if n.store != nil {
			_ = n.store.DeleteActiveMessage(ctx, "srank", entityKey)
		}
	})
}

func (n *WebhookNotifier) OnSSBossAlive(ev engine.SRankNotification) {
	n.handleHuntAlive(ev, true)
}

func (n *WebhookNotifier) OnSSBossDead(ev engine.SRankNotification) {
	n.handleHuntDead(ev, true)
}

func (n *WebhookNotifier) handleHuntAlive(ev engine.SRankNotification, isSSBoss bool) {
	route, ok := n.cfg.RoutesByDC[ev.World.DCID]
	if !ok || route.SRankWebhookURL == "" {
		return
	}

	entityKey := huntEntityKey(ev.World.WorldID, ev.Mob.MobID, ev.Instance, ev.ActorID)
	now := time.Now()

	n.mu.Lock()
	existing, exists := n.huntMsgs[entityKey]
	if exists {
		// Wait until initial POST has populated MessageID; check change & debounce window
		if existing.MessageID == "" {
			n.mu.Unlock()
			return
		}
		if existing.LastHP == ev.CurrentHP && existing.LastPlayers == ev.Players {
			n.mu.Unlock()
			return
		}
		if now.Sub(existing.LastEditAt) < n.cfg.WebhookEditDebounce {
			n.mu.Unlock()
			return
		}
		existing.LastHP = ev.CurrentHP
		existing.LastPlayers = ev.Players
		existing.LastEditAt = now
		msgID := existing.MessageID
		firstSeen := existing.FirstSeenAt
		mapURL := existing.MapURL
		webhookURL := existing.WebhookURL
		n.mu.Unlock()

		n.enqueue(func(ctx context.Context) {
			payload := buildHuntAlivePayload(route, ev, firstSeen, mapURL)
			status, err := n.editWebhookMessage(ctx, webhookURL, msgID, payload)
			if err != nil {
				if status == http.StatusNotFound {
					n.removeHuntMsg(entityKey)
				} else {
					n.logger.Warn("failed to edit S-rank webhook message", "mob", ev.Mob.Name, "world", ev.World.Name, "err", err)
				}
				return
			}
			if n.store != nil {
				_ = n.store.UpsertActiveMessage(ctx, store.ActiveMessageRecord{
					Kind:        "srank",
					EntityKey:   entityKey,
					WebhookURL:  webhookURL,
					MessageID:   msgID,
					FirstSeenAt: firstSeen,
					MapURL:      mapURL,
					LastHP:      ev.CurrentHP,
					LastPlayers: ev.Players,
					UpdatedAt:   now.Unix(),
				})
			}
		})
		return
	}

	// Reserve placeholder immediately so burst packets don't double-post initial ping
	firstSeen := ev.EventTime.Unix()
	if firstSeen <= 0 {
		firstSeen = now.Unix()
	}
	mapURL := fmt.Sprintf("https://api.ffxivsonar.com/render/map?zoneid=%d&flagx=%.1f&flagy=%.1f", ev.Zone.TerritoryID, ev.MapX, ev.MapY)
	placeholder := &activeHuntMsg{
		WebhookURL:  route.SRankWebhookURL,
		MessageID:   "", // pending initial POST
		FirstSeenAt: firstSeen,
		MapURL:      mapURL,
		LastHP:      ev.CurrentHP,
		LastPlayers: ev.Players,
		LastEditAt:  now,
	}
	n.huntMsgs[entityKey] = placeholder
	n.mu.Unlock()

	n.enqueue(func(ctx context.Context) {
		payload := buildHuntAlivePayload(route, ev, firstSeen, mapURL)
		msgID, err := n.sendWebhookMessage(ctx, route.SRankWebhookURL, payload, true)
		if err != nil || msgID == "" {
			n.logger.Error("failed to send initial S-rank webhook", "mob", ev.Mob.Name, "world", ev.World.Name, "is_ss", isSSBoss, "err", err)
			n.removeHuntMsg(entityKey)
			return
		}
		n.mu.Lock()
		placeholder.MessageID = msgID
		n.mu.Unlock()

		if n.store != nil {
			_ = n.store.UpsertActiveMessage(ctx, store.ActiveMessageRecord{
				Kind:        "srank",
				EntityKey:   entityKey,
				WebhookURL:  route.SRankWebhookURL,
				MessageID:   msgID,
				FirstSeenAt: firstSeen,
				MapURL:      mapURL,
				LastHP:      ev.CurrentHP,
				LastPlayers: ev.Players,
				UpdatedAt:   time.Now().Unix(),
			})
		}
	})
}

func (n *WebhookNotifier) handleHuntDead(ev engine.SRankNotification, isSSBoss bool) {
	route, ok := n.cfg.RoutesByDC[ev.World.DCID]
	if !ok || route.SRankWebhookURL == "" {
		return
	}

	entityKey := huntEntityKey(ev.World.WorldID, ev.Mob.MobID, ev.Instance, ev.ActorID)

	n.mu.Lock()
	existing, exists := n.huntMsgs[entityKey]
	if !exists && ev.ActorID != 0 {
		// Fallback search by world_mob_inst prefix if ActorID wasn't present on kill packet
		prefix := fmt.Sprintf("%d_%d_%d_", ev.World.WorldID, ev.Mob.MobID, ev.Instance)
		for k, v := range n.huntMsgs {
			if strings.HasPrefix(k, prefix) {
				entityKey = k
				existing = v
				exists = true
				break
			}
		}
	}
	if exists {
		delete(n.huntMsgs, entityKey)
	}
	if isSSBoss {
		ssKey := fmt.Sprintf("%d_%d_%d", ev.World.WorldID, ev.Zone.TerritoryID, ev.Instance)
		delete(n.ssMsgs, ssKey)
	}
	n.mu.Unlock()

	n.enqueue(func(ctx context.Context) {
		killUnix := ev.EventTime.Unix()
		if killUnix <= 0 {
			killUnix = time.Now().Unix()
		}

		label := "Srank"
		if isSSBoss {
			label = "SS-Rank"
		}
		var deadText string
		if ev.Instance != 0 {
			deadText = fmt.Sprintf("%s on **[%s]** - **%s** - Instance: %d has died at <t:%d:f>", label, ev.World.Name, ev.Mob.Name, ev.Instance, killUnix)
		} else {
			deadText = fmt.Sprintf("%s on **[%s]** - **%s** - has died at <t:%d:f>", label, ev.World.Name, ev.Mob.Name, killUnix)
		}
		_, _ = n.sendWebhookMessage(ctx, route.SRankWebhookURL, webhookPayload{Content: deadText}, false)

		if exists {
			n.mu.Lock()
			msgID := existing.MessageID
			firstSeen := existing.FirstSeenAt
			whURL := existing.WebhookURL
			n.mu.Unlock()
			if msgID != "" {
				deadPayload := buildHuntDeadEditPayload(route, ev, firstSeen)
				_, _ = n.editWebhookMessage(ctx, whURL, msgID, deadPayload)
			}
		}
		if n.store != nil {
			_ = n.store.DeleteActiveMessage(ctx, "srank", entityKey)
			if isSSBoss {
				ssKey := fmt.Sprintf("%d_%d_%d", ev.World.WorldID, ev.Zone.TerritoryID, ev.Instance)
				_ = n.store.DeleteActiveMessage(ctx, "ssminion", ssKey)
			}
		}
	})
}

func (n *WebhookNotifier) OnSSMinionSpawn(ev engine.SSMinionNotification) {
	route, ok := n.cfg.RoutesByDC[ev.World.DCID]
	if !ok || route.SRankWebhookURL == "" {
		return
	}

	ssKey := fmt.Sprintf("%d_%d_%d", ev.World.WorldID, ev.Zone.TerritoryID, ev.Instance)
	firstSeen := ev.EventTime.Unix()
	if firstSeen <= 0 {
		firstSeen = time.Now().Unix()
	}
	mapURL := fmt.Sprintf("https://assets.ffxivsonar.com/ssminions/%d.jpg", ev.Zone.TerritoryID)

	n.mu.Lock()
	if existing, exists := n.ssMsgs[ssKey]; exists {
		if (time.Now().Unix() - existing.FirstSeenAt) < int64(n.cfg.SSSessionTimeout.Seconds()) {
			n.mu.Unlock()
			return
		}
		delete(n.ssMsgs, ssKey)
	}
	n.ssMsgs[ssKey] = &activeHuntMsg{
		WebhookURL:  route.SRankWebhookURL,
		FirstSeenAt: firstSeen,
		MapURL:      mapURL,
	}
	n.mu.Unlock()

	n.enqueue(func(ctx context.Context) {
		var prefix string
		if route.SSMinionRoleID != "" {
			prefix = fmt.Sprintf("<@&%s> ", route.SSMinionRoleID)
		}
		var content string
		if ev.Instance != 0 {
			content = fmt.Sprintf("%sSS Minion on **[%s]** - **%s** - in **Instance: %d** spawned <t:%d:R>", prefix, ev.World.Name, ev.Zone.Name, ev.Instance, firstSeen)
		} else {
			content = fmt.Sprintf("%sSS Minion on **[%s]** - **%s** - spawned <t:%d:R>", prefix, ev.World.Name, ev.Zone.Name, firstSeen)
		}
		embed := discordEmbed{
			Title: fmt.Sprintf("SS MINIONS - **[%s]** - **%s**", ev.World.Name, ev.Zone.Name),
			Color: colorGold,
			Image: &embedImage{URL: mapURL},
		}
		msgID, err := n.sendWebhookMessage(ctx, route.SRankWebhookURL, webhookPayload{
			Content: content,
			Embeds:  []discordEmbed{embed},
		}, true)
		if err != nil {
			n.logger.Warn("failed to send SS minion spawn webhook", "world", ev.World.Name, "zone", ev.Zone.Name, "err", err)
			return
		}
		if n.store != nil && msgID != "" {
			_ = n.store.UpsertActiveMessage(ctx, store.ActiveMessageRecord{
				Kind:        "ssminion",
				EntityKey:   ssKey,
				WebhookURL:  route.SRankWebhookURL,
				MessageID:   msgID,
				FirstSeenAt: firstSeen,
				MapURL:      mapURL,
				UpdatedAt:   time.Now().Unix(),
			})
		}
	})
}

func (n *WebhookNotifier) OnSSMinionDead(ev engine.SSMinionNotification) {
	route, ok := n.cfg.RoutesByDC[ev.World.DCID]
	if !ok || route.SRankWebhookURL == "" {
		return
	}
	killUnix := ev.EventTime.Unix()
	if killUnix <= 0 {
		killUnix = time.Now().Unix()
	}

	n.enqueue(func(ctx context.Context) {
		var text string
		if ev.Instance != 0 {
			text = fmt.Sprintf("SS Minion on **[%s]** - **%s** - **x** **%.1f** **y** **%.1f** in Instance: %d has died at <t:%d:f>",
				ev.World.Name, ev.Zone.Name, ev.MapX, ev.MapY, ev.Instance, killUnix)
		} else {
			text = fmt.Sprintf("SS Minion on **[%s]** - **%s** - **x** **%.1f** **y** **%.1f** - has died at <t:%d:f>",
				ev.World.Name, ev.Zone.Name, ev.MapX, ev.MapY, killUnix)
		}
		_, _ = n.sendWebhookMessage(ctx, route.SRankWebhookURL, webhookPayload{Content: text}, false)
	})
}

func (n *WebhookNotifier) OnFateUpdate(ev engine.FateNotification) {
	route, ok := n.cfg.RoutesByDC[ev.World.DCID]
	if !ok {
		return
	}

	webhookURL := route.TriggerFateURL
	if ev.Fate.Category == "worldboss" {
		if route.SpecialFateURL != "" {
			webhookURL = route.SpecialFateURL
		}
	}
	if webhookURL == "" {
		return
	}
	roleID := route.FateRoleByFateID[ev.Fate.FateID]

	fateKey := fmt.Sprintf("%d_%d_%d", ev.World.WorldID, ev.Fate.FateID, ev.Instance)
	now := time.Now()
	isTerminal := ev.Status == 3 || ev.Status == 4

	n.mu.Lock()
	existing, exists := n.fateMsgs[fateKey]
	if exists && (now.Unix()-existing.FirstSeenAt) > 2100 {
		// Retire stale >35m message so a brand-new FATE pop starts a fresh notification
		delete(n.fateMsgs, fateKey)
		exists = false
	}

	if exists {
		if !isTerminal && existing.LastProgress == ev.Progress && existing.LastStatus == ev.Status {
			n.mu.Unlock()
			return
		}
		if !isTerminal && existing.LastStatus == ev.Status && now.Sub(existing.LastEditAt) < n.cfg.FateEditDebounce {
			n.mu.Unlock()
			return
		}
		existing.LastProgress = ev.Progress
		existing.LastStatus = ev.Status
		existing.LastEditAt = now
		msgID := existing.MessageID
		firstSeen := existing.FirstSeenAt
		mapURL := existing.MapURL
		whURL := existing.WebhookURL
		if isTerminal {
			delete(n.fateMsgs, fateKey)
		}
		n.mu.Unlock()

		if msgID == "" {
			return
		}

		n.enqueue(func(ctx context.Context) {
			payload := buildFatePayload(roleID, ev, mapURL)
			status, err := n.editWebhookMessage(ctx, whURL, msgID, payload)
			if err != nil && status == http.StatusNotFound {
				n.mu.Lock()
				delete(n.fateMsgs, fateKey)
				n.mu.Unlock()
				if n.store != nil {
					_ = n.store.DeleteActiveMessage(ctx, "fate", fateKey)
				}
				return
			}
			if n.store != nil {
				if isTerminal {
					_ = n.store.DeleteActiveMessage(ctx, "fate", fateKey)
				} else {
					_ = n.store.UpsertActiveMessage(ctx, store.ActiveMessageRecord{
						Kind:         "fate",
						EntityKey:    fateKey,
						WebhookURL:   whURL,
						MessageID:    msgID,
						FirstSeenAt:  firstSeen,
						MapURL:       mapURL,
						LastProgress: ev.Progress,
						LastStatus:   ev.Status,
						UpdatedAt:    now.Unix(),
					})
				}
			}
		})
		return
	}

	// Don't open a brand-new ping on an already finished FATE packet if we missed its start
	if isTerminal {
		n.mu.Unlock()
		return
	}

	firstSeen := ev.EventTime.Unix()
	if firstSeen <= 0 {
		firstSeen = now.Unix()
	}
	mapURL := fmt.Sprintf("https://api.ffxivsonar.com/render/map?zoneid=%d&flagx=%.1f&flagy=%.1f&fate=true", ev.Zone.TerritoryID, ev.MapX, ev.MapY)
	n.fateMsgs[fateKey] = &activeFateMsg{
		WebhookURL:   webhookURL,
		FirstSeenAt:  firstSeen,
		MapURL:       mapURL,
		LastProgress: ev.Progress,
		LastStatus:   ev.Status,
		LastEditAt:   now,
	}
	n.mu.Unlock()

	n.enqueue(func(ctx context.Context) {
		payload := buildFatePayload(roleID, ev, mapURL)
		msgID, err := n.sendWebhookMessage(ctx, webhookURL, payload, true)
		if err != nil || msgID == "" {
			n.logger.Error("failed to send FATE webhook", "fate", ev.Fate.Title, "world", ev.World.Name, "err", err)
			n.mu.Lock()
			delete(n.fateMsgs, fateKey)
			n.mu.Unlock()
			return
		}

		n.mu.Lock()
		if cur, ok := n.fateMsgs[fateKey]; ok {
			cur.MessageID = msgID
		}
		n.mu.Unlock()

		if n.store != nil {
			_ = n.store.UpsertActiveMessage(ctx, store.ActiveMessageRecord{
				Kind:         "fate",
				EntityKey:    fateKey,
				WebhookURL:   webhookURL,
				MessageID:    msgID,
				FirstSeenAt:  firstSeen,
				MapURL:       mapURL,
				LastProgress: ev.Progress,
				LastStatus:   ev.Status,
				UpdatedAt:    time.Now().Unix(),
			})
		}
	})
}

func (n *WebhookNotifier) removeHuntMsg(entityKey string) {
	n.mu.Lock()
	delete(n.huntMsgs, entityKey)
	n.mu.Unlock()
	if n.store != nil {
		_ = n.store.DeleteActiveMessage(context.Background(), "srank", entityKey)
	}
}

func buildRoleMentions(ids ...string) string {
	var parts []string
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id != "" {
			parts = append(parts, "<@&"+id+">")
		}
	}
	return strings.Join(parts, " ")
}

func buildHuntAlivePayload(route config.DCRoute, ev engine.SRankNotification, firstSeen int64, mapURL string) webhookPayload {
	mentions := buildRoleMentions(route.SRankRoleID, route.ExpansionRoles[ev.Zone.Expansion])
	prefix := ""
	if mentions != "" {
		prefix = mentions + " "
	}

	var content string
	if ev.Instance != 0 {
		content = fmt.Sprintf("%son **[%s]** - **%s** in **Instance: %d** spawned <t:%d:R>", prefix, ev.World.Name, ev.Mob.Name, ev.Instance, firstSeen)
	} else {
		content = fmt.Sprintf("%son **[%s]** - **%s** spawned <t:%d:R>", prefix, ev.World.Name, ev.Mob.Name, firstSeen)
	}

	hpPct := 100.0
	if ev.MaxHP > 0 {
		hpPct = math.Round((float64(ev.CurrentHP)/float64(ev.MaxHP))*1000.0) / 10.0
	}

	fields := []embedField{
		{Name: "Zone:", Value: ev.Zone.Name, Inline: false},
		{Name: "Players:", Value: fmt.Sprintf("%d", ev.Players), Inline: true},
		{Name: "HP %", Value: fmt.Sprintf("%.1f", hpPct), Inline: true},
	}
	if ev.Instance != 0 {
		fields = append(fields, embedField{Name: "Instance:", Value: fmt.Sprintf("%d", ev.Instance), Inline: true})
	}
	fields = append(fields, embedField{
		Name:   "Teleporter:",
		Value:  fmt.Sprintf("/ctp %.1f %.1f : %s", ev.MapX, ev.MapY, ev.Zone.Name),
		Inline: false,
	})

	embed := discordEmbed{
		Title:  fmt.Sprintf("%s - %s - x %.1f y %.1f", ev.World.Name, ev.Mob.Name, ev.MapX, ev.MapY),
		Color:  colorGold,
		Fields: fields,
		Image:  &embedImage{URL: mapURL},
	}
	return webhookPayload{
		Content: content,
		Embeds:  []discordEmbed{embed},
	}
}

func buildHuntDeadEditPayload(route config.DCRoute, ev engine.SRankNotification, firstSeen int64) webhookPayload {
	mentions := buildRoleMentions(route.SRankRoleID, route.ExpansionRoles[ev.Zone.Expansion])
	prefix := ""
	if mentions != "" {
		prefix = mentions + " "
	}

	var content string
	if ev.Instance != 0 {
		content = fmt.Sprintf("%son **[%s]** - **%s** in **Instance: %d** spawned <t:%d:R>", prefix, ev.World.Name, ev.Mob.Name, ev.Instance, firstSeen)
	} else {
		content = fmt.Sprintf("%son **[%s]** - **%s** spawned <t:%d:R>", prefix, ev.World.Name, ev.Mob.Name, firstSeen)
	}

	embed := discordEmbed{
		Title: fmt.Sprintf("~~%s - %s - x %.1f y %.1f~~", ev.World.Name, ev.Mob.Name, ev.MapX, ev.MapY),
		Color: colorDead,
		Fields: []embedField{
			{Name: "~~Players:~~", Value: fmt.Sprintf("%d", ev.Players), Inline: true},
			{Name: "~~HP %~~", Value: "~~0 %~~", Inline: true},
		},
	}
	return webhookPayload{
		Content: content,
		Embeds:  []discordEmbed{embed},
	}
}

func buildFatePayload(roleID string, ev engine.FateNotification, mapURL string) webhookPayload {
	mentions := buildRoleMentions(roleID)
	prefix := ""
	if mentions != "" {
		prefix = mentions + " "
	}

	var content string
	if ev.Instance != 0 {
		content = fmt.Sprintf("%s%s on **%s** in **Instance: %d**", prefix, ev.Fate.Title, ev.World.Name, ev.Instance)
	} else {
		content = fmt.Sprintf("%s%s on **%s**", prefix, ev.Fate.Title, ev.World.Name)
	}

	statusLabel := seed.FateStatusLabel(ev.Status)
	if ev.Fate.StreakRequired > 1 {
		statusLabel = fmt.Sprintf("%s  •  Streak: **%d / %d**", statusLabel, ev.Streak, ev.Fate.StreakRequired)
	}

	color := colorPurple
	switch ev.Status {
	case 3:
		color = colorGreen
	case 4:
		color = colorDead
	}

	timerStr := formatFateTimer(ev.Status, ev.StartTimeMs, ev.DurationMs, ev.EventTime)

	fields := []embedField{
		{Name: "Progress:", Value: fmt.Sprintf("%d %%", ev.Progress), Inline: true},
		{Name: "Zone:", Value: ev.Zone.Name, Inline: true},
		{Name: "Status", Value: statusLabel, Inline: false},
		{Name: "Timer", Value: timerStr, Inline: false},
		{Name: "Teleporter:", Value: fmt.Sprintf("/ctp %.1f %.1f : %s", ev.MapX, ev.MapY, ev.Zone.Name), Inline: false},
	}

	embed := discordEmbed{
		Title:  fmt.Sprintf("**[%s] %s**", ev.World.Name, ev.Fate.Title),
		Color:  color,
		Fields: fields,
		Image:  &embedImage{URL: mapURL},
	}
	return webhookPayload{
		Content: content,
		Embeds:  []discordEmbed{embed},
	}
}

func formatFateTimer(status int, startMs, durMs int64, now time.Time) string {
	switch status {
	case 1:
		if startMs <= 0 {
			return "Waiting for NPC trigger"
		}
	case 3:
		return fmt.Sprintf("Completed (<t:%d:R>)", now.Unix())
	case 4:
		return fmt.Sprintf("Failed (<t:%d:R>)", now.Unix())
	}
	if startMs <= 0 || durMs <= 0 {
		return "Active"
	}
	startSec := float64(startMs) / 1000.0
	durSec := float64(durMs) / 1000.0
	elapsed := float64(now.Unix()) - startSec
	rem := math.Max(0, durSec-elapsed)
	endUnix := (startMs + durMs) / 1000

	remM, remS := int(rem)/60, int(rem)%60
	durM, durS := int(durSec)/60, int(durSec)%60
	return fmt.Sprintf("%02d:%02d / %02d:%02d (ends <t:%d:R>)", remM, remS, durM, durS, endUnix)
}

func huntEntityKey(worldID uint16, mobID uint32, inst uint8, actorID uint64) string {
	return fmt.Sprintf("%d_%d_%d_%d", worldID, mobID, inst, actorID)
}

// Low-level Discord Webhook HTTP execution with automatic 429 Retry-After backoff

func (n *WebhookNotifier) sendWebhookMessage(ctx context.Context, webhookURL string, payload webhookPayload, wait bool) (string, error) {
	if n.cfg.DebugOnlyMode {
		if n.cfg.DebugWebhookURL == "" {
			return "", fmt.Errorf("debug-only mode active but DEBUG_URL is empty")
		}
		webhookURL = n.cfg.DebugWebhookURL
		payload.AllowedMentions = &allowedMentions{Parse: []string{}}
	}
	u, err := url.Parse(webhookURL)
	if err != nil {
		return "", err
	}
	q := u.Query()
	if wait {
		q.Set("wait", "true")
	}
	u.RawQuery = q.Encode()

	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	respBody, _, err := n.doDiscordJSON(ctx, http.MethodPost, u.String(), body)
	if err != nil {
		return "", err
	}
	if !wait || len(respBody) == 0 {
		return "", nil
	}
	var out webhookResponse
	if err := json.Unmarshal(respBody, &out); err != nil {
		return "", err
	}
	return out.ID, nil
}

func (n *WebhookNotifier) editWebhookMessage(ctx context.Context, webhookURL, messageID string, payload webhookPayload) (int, error) {
	if n.cfg.DebugOnlyMode {
		if n.cfg.DebugWebhookURL == "" {
			return 0, fmt.Errorf("debug-only mode active but DEBUG_URL is empty")
		}
		webhookURL = n.cfg.DebugWebhookURL
		payload.AllowedMentions = &allowedMentions{Parse: []string{}}
	}
	u, err := url.Parse(webhookURL)
	if err != nil {
		return 0, err
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/messages/" + messageID
	u.RawQuery = ""

	body, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	_, status, err := n.doDiscordJSON(ctx, http.MethodPatch, u.String(), body)
	return status, err
}

func (n *WebhookNotifier) doDiscordJSON(ctx context.Context, method, endpoint string, body []byte) ([]byte, int, error) {
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "HuntMe-Discord/1.0")

		resp, err := n.client.Do(req)
		if err != nil {
			return nil, 0, err
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()

		if resp.StatusCode == http.StatusTooManyRequests && attempt == 0 {
			var rl rateLimitResponse
			wait := 1500 * time.Millisecond
			if json.Unmarshal(raw, &rl) == nil && rl.RetryAfter > 0 {
				wait = time.Duration(rl.RetryAfter*1000)*time.Millisecond + 150*time.Millisecond
			}
			select {
			case <-ctx.Done():
				return nil, resp.StatusCode, ctx.Err()
			case <-time.After(wait):
				continue
			}
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, resp.StatusCode, fmt.Errorf("discord webhook HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		return raw, resp.StatusCode, nil
	}
	return nil, http.StatusTooManyRequests, fmt.Errorf("discord webhook rate limit exceeded")
}
