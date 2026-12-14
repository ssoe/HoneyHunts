package bot

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/ssoe/HoneyHunts/internal/config"
	"github.com/ssoe/HoneyHunts/internal/engine"
	"github.com/ssoe/HoneyHunts/internal/maprender"
	"github.com/ssoe/HoneyHunts/internal/seed"
	"github.com/ssoe/HoneyHunts/internal/store"
)

type Bot struct {
	cfg      config.Config
	bundle   *seed.Bundle
	engine   *engine.Engine
	renderer *maprender.Renderer
	logger   *slog.Logger

	session      *discordgo.Session
	registeredID []*discordgo.ApplicationCommand
}

func New(cfg config.Config, bundle *seed.Bundle, eng *engine.Engine, renderer *maprender.Renderer, logger *slog.Logger) *Bot {
	return &Bot{
		cfg:      cfg,
		bundle:   bundle,
		engine:   eng,
		renderer: renderer,
		logger:   logger,
	}
}

func (b *Bot) Start() error {
	if b.cfg.DiscordToken == "" {
		b.logger.Warn("DISCORD_TOKEN is empty; Discord command bot disabled (webhooks still active)")
		return nil
	}

	dg, err := discordgo.New("Bot " + b.cfg.DiscordToken)
	if err != nil {
		return fmt.Errorf("create discord session: %w", err)
	}
	dg.Identify.Intents = discordgo.IntentsGuilds | discordgo.IntentsGuildMessages | discordgo.IntentsDirectMessages | discordgo.IntentsMessageContent

	dg.AddHandler(b.onMessageCreate)
	dg.AddHandler(b.onInteractionCreate)

	if err := dg.Open(); err != nil {
		return fmt.Errorf("open discord gateway: %w", err)
	}
	b.session = dg

	b.logger.Info("Discord bot connected", "user", dg.State.User.Username, "prefix", b.cfg.CommandPrefix)
	if err := b.registerSlashCommands(); err != nil {
		b.logger.Warn("failed to register slash commands (prefix commands still work)", "err", err)
	}
	return nil
}

func (b *Bot) Close() {
	if b.session != nil {
		_ = b.session.Close()
	}
}

func (b *Bot) registerSlashCommands() error {
	managePerm := int64(discordgo.PermissionManageServer)
	minInst := 0.0
	maxInst := 6.0

	fateChoices := make([]*discordgo.ApplicationCommandOptionChoice, 0, len(b.bundle.FateList))
	for _, f := range b.bundle.FateList {
		fateChoices = append(fateChoices, &discordgo.ApplicationCommandOptionChoice{
			Name:  fmt.Sprintf("%s (%s)", capitalizeFirst(f.Command), f.Name),
			Value: f.Command,
		})
	}

	cmds := []*discordgo.ApplicationCommand{
		{
			Name:        "map",
			Description: "Render S-rank spawn mapping & respawn window for a mob/zone on a world",
			Options: []*discordgo.ApplicationCommandOption{
				{
					Type:         discordgo.ApplicationCommandOptionString,
					Name:         "mob",
					Description:  "S-rank mob name or zone name (e.g. Garlok, Sansheya, Shaaloani)",
					Required:     true,
					Autocomplete: true,
				},
				{
					Type:         discordgo.ApplicationCommandOptionString,
					Name:         "world",
					Description:  "FFXIV World name (e.g. Twintania, Odin, Ragnarok)",
					Required:     true,
					Autocomplete: true,
				},
				{
					Type:        discordgo.ApplicationCommandOptionInteger,
					Name:        "instance",
					Description: "Zone instance number (1-6 for instanced zones, 0 for uninstanced)",
					Required:    false,
					MinValue:    &minInst,
					MaxValue:    maxInst,
				},
			},
		},
		{
			Name:        "fate",
			Description: "Show recent FATE history, completion streak, and S-rank window status",
			Options: []*discordgo.ApplicationCommandOption{
				{
					Type:        discordgo.ApplicationCommandOptionString,
					Name:        "name",
					Description: "Tracked S-rank trigger or World Boss FATE",
					Required:    true,
					Choices:     fateChoices,
				},
				{
					Type:         discordgo.ApplicationCommandOptionString,
					Name:         "world",
					Description:  "FFXIV World name (e.g. Twintania, Odin, Ragnarok)",
					Required:     true,
					Autocomplete: true,
				},
				{
					Type:        discordgo.ApplicationCommandOptionInteger,
					Name:        "instance",
					Description: "Zone instance number (1-6 for instanced zones, 0 for uninstanced)",
					Required:    false,
					MinValue:    &minInst,
					MaxValue:    maxInst,
				},
			},
		},
		{
			Name:                     "fixmap",
			Description:              "Admin: Clear stale or bad S-rank mapping points for a zone on a world",
			DefaultMemberPermissions: &managePerm,
			Options: []*discordgo.ApplicationCommandOption{
				{
					Type:         discordgo.ApplicationCommandOptionString,
					Name:         "mob",
					Description:  "S-rank mob name or zone name",
					Required:     true,
					Autocomplete: true,
				},
				{
					Type:         discordgo.ApplicationCommandOptionString,
					Name:         "world",
					Description:  "FFXIV World name",
					Required:     true,
					Autocomplete: true,
				},
				{
					Type:        discordgo.ApplicationCommandOptionInteger,
					Name:        "instance",
					Description: "Zone instance number (0 = uninstanced)",
					Required:    false,
					MinValue:    &minInst,
					MaxValue:    maxInst,
				},
				{
					Type:        discordgo.ApplicationCommandOptionInteger,
					Name:        "before_epoch",
					Description: "Optional Unix timestamp (seconds): only remove points older than this",
					Required:    false,
				},
			},
		},
		{
			Name:                     "maintmode",
			Description:              "Admin: Record FFXIV maintenance end time, pruning old mapping & applying post-maint windows",
			DefaultMemberPermissions: &managePerm,
			Options: []*discordgo.ApplicationCommandOption{
				{
					Type:        discordgo.ApplicationCommandOptionInteger,
					Name:        "epoch",
					Description: "Maintenance end Unix epoch in seconds (defaults to current time if omitted)",
					Required:    false,
				},
				{
					Type:        discordgo.ApplicationCommandOptionString,
					Name:        "scope",
					Description: "Target scope (ALL, EU, OCE, Light, Chaos, Materia, or World name)",
					Required:    false,
				},
			},
		},
	}

	appID := b.session.State.User.ID
	registered, err := b.session.ApplicationCommandBulkOverwrite(appID, b.cfg.DiscordGuildID, cmds)
	if err != nil {
		return err
	}
	b.registeredID = registered
	b.logger.Info("registered Discord slash commands", "count", len(registered), "guild_id", b.cfg.DiscordGuildID)
	return nil
}

// Prefix command handler (!map, !senmurv, !orghana, !sansheya, !minhocao, !fate, !fixmap, !maintmode)

func (b *Bot) onMessageCreate(s *discordgo.Session, m *discordgo.MessageCreate) {
	if m.Author == nil || m.Author.Bot {
		return
	}
	content := strings.TrimSpace(m.Content)
	if !strings.HasPrefix(content, b.cfg.CommandPrefix) {
		return
	}

	cmdline := strings.TrimSpace(strings.TrimPrefix(content, b.cfg.CommandPrefix))
	tokens := splitArgs(cmdline)
	if len(tokens) == 0 {
		return
	}
	cmd := strings.ToLower(tokens[0])
	args := tokens[1:]

	switch cmd {
	case "map":
		mobQuery, worldQuery, inst, ok := parseMobWorldInstArgs(args)
		if !ok {
			_, _ = s.ChannelMessageSend(m.ChannelID, fmt.Sprintf("Usage: `%smap <mob or zone> <world> [instance]` (e.g. `%smap garlok twin` or `%smap sansheya odin 1`)", b.cfg.CommandPrefix, b.cfg.CommandPrefix, b.cfg.CommandPrefix))
			return
		}
		embed, imgBytes, fileName, errMsg := b.buildMapResponse(mobQuery, worldQuery, inst)
		if errMsg != "" {
			_, _ = s.ChannelMessageSend(m.ChannelID, errMsg)
			return
		}
		_, _ = s.ChannelMessageSendComplex(m.ChannelID, &discordgo.MessageSend{
			Embeds: []*discordgo.MessageEmbed{embed},
			Files: []*discordgo.File{
				{
					Name:        fileName,
					ContentType: "image/jpeg",
					Reader:      bytes.NewReader(imgBytes),
				},
			},
		})

	case "senmurv", "orghana", "sansheya", "minhocao", "serpent", "mascot":
		if len(args) < 1 {
			_, _ = s.ChannelMessageSend(m.ChannelID, fmt.Sprintf("Usage: `%s%s <world> [instance]`", b.cfg.CommandPrefix, cmd))
			return
		}
		inst := uint8(0)
		if len(args) >= 2 {
			if n, err := strconv.Atoi(args[1]); err == nil && n >= 0 && n <= 6 {
				inst = uint8(n)
			}
		}
		embed, errMsg := b.buildFateHistoryResponse(cmd, args[0], inst)
		if errMsg != "" {
			_, _ = s.ChannelMessageSend(m.ChannelID, errMsg)
			return
		}
		_, _ = s.ChannelMessageSendEmbed(m.ChannelID, embed)

	case "fate":
		if len(args) < 2 {
			_, _ = s.ChannelMessageSend(m.ChannelID, fmt.Sprintf("Usage: `%sfate <senmurv|orghana|sansheya|minhocao|serpent|mascot> <world> [instance]`", b.cfg.CommandPrefix))
			return
		}
		inst := uint8(0)
		if len(args) >= 3 {
			if n, err := strconv.Atoi(args[2]); err == nil && n >= 0 && n <= 6 {
				inst = uint8(n)
			}
		}
		embed, errMsg := b.buildFateHistoryResponse(args[0], args[1], inst)
		if errMsg != "" {
			_, _ = s.ChannelMessageSend(m.ChannelID, errMsg)
			return
		}
		_, _ = s.ChannelMessageSendEmbed(m.ChannelID, embed)

	case "fixmap":
		if !b.isAuthorizedAdmin(s, m.GuildID, m.ChannelID, m.Author.ID, m.Member) {
			_, _ = s.ChannelMessageSend(m.ChannelID, "You don't have permission to run `fixmap`.")
			return
		}
		mobQuery, worldQuery, inst, beforeEpoch, ok := parseFixmapArgs(args)
		if !ok {
			_, _ = s.ChannelMessageSend(m.ChannelID, fmt.Sprintf("Usage: `%sfixmap <mob or zone> <world> [instance] [before_epoch]`", b.cfg.CommandPrefix))
			return
		}
		msg := b.executeFixmap(mobQuery, worldQuery, inst, beforeEpoch)
		_, _ = s.ChannelMessageSend(m.ChannelID, msg)

	case "maintmode":
		if !b.isAuthorizedAdmin(s, m.GuildID, m.ChannelID, m.Author.ID, m.Member) {
			_, _ = s.ChannelMessageSend(m.ChannelID, "You don't have permission to run `maintmode`.")
			return
		}
		epoch := time.Now().Unix()
		scope := "ALL"
		if len(args) >= 1 {
			if parsed, err := strconv.ParseInt(args[0], 10, 64); err == nil {
				epoch = parsed
				if len(args) >= 2 {
					scope = args[1]
				}
			} else {
				scope = args[0]
			}
		}
		msg := b.executeMaintMode(epoch, scope)
		_, _ = s.ChannelMessageSend(m.ChannelID, msg)
	}
}

// Slash command & Autocomplete handler

func (b *Bot) onInteractionCreate(s *discordgo.Session, i *discordgo.InteractionCreate) {
	switch i.Type {
	case discordgo.InteractionApplicationCommandAutocomplete:
		b.handleAutocomplete(s, i)
	case discordgo.InteractionApplicationCommand:
		b.handleSlashCommand(s, i)
	}
}

func (b *Bot) handleAutocomplete(s *discordgo.Session, i *discordgo.InteractionCreate) {
	data := i.ApplicationCommandData()
	var focused *discordgo.ApplicationCommandInteractionDataOption
	for _, opt := range data.Options {
		if opt.Focused {
			focused = opt
			break
		}
	}
	if focused == nil {
		return
	}

	q := strings.ToLower(strings.TrimSpace(focused.StringValue()))
	var choices []*discordgo.ApplicationCommandOptionChoice

	switch focused.Name {
	case "mob":
		for _, m := range b.bundle.SRankList {
			z := b.bundle.Zones[m.TerritoryID]
			label := fmt.Sprintf("%s — %s", m.Name, z.Name)
			if q == "" || strings.Contains(strings.ToLower(m.Name), q) || strings.Contains(strings.ToLower(z.Name), q) {
				choices = append(choices, &discordgo.ApplicationCommandOptionChoice{
					Name:  truncateChoice(label),
					Value: m.Name,
				})
				if len(choices) >= 25 {
					break
				}
			}
		}

	case "world":
		for _, w := range b.bundle.WorldList {
			dc := b.bundle.DCByID[w.DCID]
			label := fmt.Sprintf("%s (%s)", w.Name, dc.Name)
			if q == "" || strings.HasPrefix(strings.ToLower(w.Name), q) || strings.Contains(strings.ToLower(w.Name), q) {
				choices = append(choices, &discordgo.ApplicationCommandOptionChoice{
					Name:  truncateChoice(label),
					Value: w.Name,
				})
				if len(choices) >= 25 {
					break
				}
			}
		}
	}

	_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionApplicationCommandAutocompleteResult,
		Data: &discordgo.InteractionResponseData{Choices: choices},
	})
}

func (b *Bot) handleSlashCommand(s *discordgo.Session, i *discordgo.InteractionCreate) {
	data := i.ApplicationCommandData()
	opts := make(map[string]*discordgo.ApplicationCommandInteractionDataOption, len(data.Options))
	for _, o := range data.Options {
		opts[o.Name] = o
	}

	switch data.Name {
	case "map":
		_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
		})
		mobQ := optString(opts, "mob")
		worldQ := optString(opts, "world")
		inst := uint8(optInt(opts, "instance", 0))

		embed, imgBytes, fileName, errMsg := b.buildMapResponse(mobQ, worldQ, inst)
		if errMsg != "" {
			_, _ = s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &errMsg})
			return
		}
		_, _ = s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{
			Embeds: &[]*discordgo.MessageEmbed{embed},
			Files: []*discordgo.File{
				{
					Name:        fileName,
					ContentType: "image/jpeg",
					Reader:      bytes.NewReader(imgBytes),
				},
			},
		})

	case "fate":
		fateQ := optString(opts, "name")
		worldQ := optString(opts, "world")
		inst := uint8(optInt(opts, "instance", 0))
		embed, errMsg := b.buildFateHistoryResponse(fateQ, worldQ, inst)
		if errMsg != "" {
			_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
				Type: discordgo.InteractionResponseChannelMessageWithSource,
				Data: &discordgo.InteractionResponseData{Content: errMsg, Flags: discordgo.MessageFlagsEphemeral},
			})
			return
		}
		_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Embeds: []*discordgo.MessageEmbed{embed}},
		})

	case "fixmap":
		userID := interactionUserID(i)
		if !b.isAuthorizedAdmin(s, i.GuildID, i.ChannelID, userID, i.Member) {
			_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
				Type: discordgo.InteractionResponseChannelMessageWithSource,
				Data: &discordgo.InteractionResponseData{Content: "You don't have permission to run `/fixmap`.", Flags: discordgo.MessageFlagsEphemeral},
			})
			return
		}
		msg := b.executeFixmap(
			optString(opts, "mob"),
			optString(opts, "world"),
			uint8(optInt(opts, "instance", 0)),
			optInt(opts, "before_epoch", 0),
		)
		_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Content: msg},
		})

	case "maintmode":
		userID := interactionUserID(i)
		if !b.isAuthorizedAdmin(s, i.GuildID, i.ChannelID, userID, i.Member) {
			_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
				Type: discordgo.InteractionResponseChannelMessageWithSource,
				Data: &discordgo.InteractionResponseData{Content: "You don't have permission to run `/maintmode`.", Flags: discordgo.MessageFlagsEphemeral},
			})
			return
		}
		epoch := optInt(opts, "epoch", time.Now().Unix())
		scope := optString(opts, "scope")
		if scope == "" {
			scope = "ALL"
		}
		msg := b.executeMaintMode(epoch, scope)
		_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Content: msg},
		})
	}
}

// Response builders

func (b *Bot) buildMapResponse(mobQuery, worldQuery string, requestedInst uint8) (*discordgo.MessageEmbed, []byte, string, string) {
	mob, zone, okM := b.bundle.MatchSRankOrZone(mobQuery)
	if !okM {
		return nil, nil, "", fmt.Sprintf("No S-rank or zone matches `%s`.", mobQuery)
	}
	world, okW := b.bundle.MatchWorld(worldQuery)
	if !okW {
		return nil, nil, "", fmt.Sprintf("Unknown world `%s`.", worldQuery)
	}

	inst := requestedInst
	activeInsts := b.engine.ActiveInstancesForZone(world.WorldID, zone.TerritoryID)
	snap, ok := b.engine.GetZoneMapSnapshot(world.WorldID, zone.TerritoryID, inst, time.Now().UTC())
	if !ok {
		return nil, nil, "", "Could not load zone snapshot."
	}

	// If user didn't pass an explicit instance (0) on an instanced zone that has live data in instance 1..N, default to active instance 1.
	if requestedInst == 0 && len(snap.Eliminated) == 0 && snap.MobState == nil && len(activeInsts) > 0 {
		inst = activeInsts[0]
		if alt, okAlt := b.engine.GetZoneMapSnapshot(world.WorldID, zone.TerritoryID, inst, time.Now().UTC()); okAlt {
			snap = alt
		}
	}

	imgBytes, err := b.renderer.RenderZoneMap(snap)
	if err != nil {
		b.logger.Error("failed to render zone map", "zone", zone.Name, "err", err)
		return nil, nil, "", fmt.Sprintf("Failed to render map: %v", err)
	}

	fileName := fmt.Sprintf("map_%d_%d_%d.jpg", world.WorldID, zone.TerritoryID, inst)
	title := fmt.Sprintf("%s — %s (%s)", mob.Name, zone.Name, world.Name)
	if inst > 0 {
		title = fmt.Sprintf("%s — %s (%s • Instance %d)", mob.Name, zone.Name, world.Name, inst)
	}

	totalPts := len(snap.Points)
	remPts := len(snap.RemainingPoints)
	elimPts := len(snap.Eliminated)

	var spotsValue string
	switch {
	case remPts == 1:
		pt := snap.RemainingPoints[0]
		spotsValue = fmt.Sprintf("🎯 **1 / %d — FINAL SPOT: (%.1f, %.1f)**\n`/ctp %.1f %.1f : %s`",
			totalPts, pt.MapX, pt.MapY, pt.MapX, pt.MapY, zone.Name)
	case remPts > 1 && remPts <= 4:
		coords := make([]string, 0, remPts)
		sortedRem := append([]seed.SpawnPoint(nil), snap.RemainingPoints...)
		sort.Slice(sortedRem, func(i, j int) bool {
			if sortedRem[i].MapX != sortedRem[j].MapX {
				return sortedRem[i].MapX < sortedRem[j].MapX
			}
			return sortedRem[i].MapY < sortedRem[j].MapY
		})
		for _, pt := range sortedRem {
			tag := ""
			if pt.IsNonBPoint {
				tag = " *(S-only)*"
			}
			coords = append(coords, fmt.Sprintf("`(%.1f, %.1f)`%s", pt.MapX, pt.MapY, tag))
		}
		spotsValue = fmt.Sprintf("**%d / %d** possible (%d eliminated)\nRemaining: %s", remPts, totalPts, elimPts, strings.Join(coords, ", "))
	default:
		spotsValue = fmt.Sprintf("**%d / %d** possible (%d eliminated)", remPts, totalPts, elimPts)
	}

	windowValue, embedColor := formatCycleWindow(snap.Window, snap.MobState, zone, remPts == 1)

	fields := []*discordgo.MessageEmbedField{
		{Name: "Spawn Spots", Value: spotsValue, Inline: true},
		{Name: "Respawn Window", Value: windowValue, Inline: true},
	}
	if mob.SpawnConditionSummary != "" {
		fields = append(fields, &discordgo.MessageEmbedField{
			Name:   "Spawn Condition",
			Value:  mob.SpawnConditionSummary,
			Inline: false,
		})
	}

	var footer *discordgo.MessageEmbedFooter
	if len(activeInsts) > 0 {
		strs := make([]string, 0, len(activeInsts))
		for _, id := range activeInsts {
			strs = append(strs, strconv.Itoa(int(id)))
		}
		footer = &discordgo.MessageEmbedFooter{
			Text: fmt.Sprintf("Observed active instances in %s on %s: %s", zone.Name, world.Name, strings.Join(strs, ", ")),
		}
	}

	embed := &discordgo.MessageEmbed{
		Title:  title,
		Color:  embedColor,
		Fields: fields,
		Image: &discordgo.MessageEmbedImage{
			URL: "attachment://" + fileName,
		},
		Footer: footer,
	}
	return embed, imgBytes, fileName, ""
}

func (b *Bot) buildFateHistoryResponse(fateQuery, worldQuery string, inst uint8) (*discordgo.MessageEmbed, string) {
	fate, okF := b.bundle.MatchFate(fateQuery)
	if !okF {
		return nil, fmt.Sprintf("Unknown FATE `%s`.", fateQuery)
	}
	world, okW := b.bundle.MatchWorld(worldQuery)
	if !okW {
		return nil, fmt.Sprintf("Unknown world `%s`.", worldQuery)
	}
	zone := b.bundle.Zones[fate.TerritoryID]

	recs, streak, win, err := b.engine.GetFateHistory(context.Background(), fate.FateID, world.WorldID, inst, 5)
	if err != nil {
		return nil, fmt.Sprintf("Database error: %v", err)
	}

	title := fmt.Sprintf("%s — %s", fate.Title, world.Name)
	if inst > 0 {
		title = fmt.Sprintf("%s — %s (Instance %d)", fate.Title, world.Name, inst)
	}

	var lines []string
	if len(recs) == 0 {
		lines = append(lines, "*No recorded FATE events yet for this world/instance.*")
	} else {
		for _, r := range recs {
			icon := "🔹"
			label := seed.FateStatusLabel(r.Status)
			switch r.Status {
			case 1:
				icon = "💬"
			case 2:
				icon = "⚔️"
				label = fmt.Sprintf("Running (%d%%)", r.Progress)
			case 3:
				icon = "✅"
			case 4:
				icon = "❌"
			}
			lines = append(lines, fmt.Sprintf("%s **%s** — <t:%d:f> (<t:%d:R>)", icon, label, r.UpdatedAt, r.UpdatedAt))
		}
	}

	var fields []*discordgo.MessageEmbedField
	if fate.StreakRequired > 1 {
		fields = append(fields, &discordgo.MessageEmbedField{
			Name:   "Completed Streak",
			Value:  fmt.Sprintf("**%d / %d** in a row", streak, fate.StreakRequired),
			Inline: true,
		})
	}
	if fate.LinkedMobID != 0 {
		sMob := b.bundle.Mobs[fate.LinkedMobID]
		winText, _ := formatCycleWindow(win, nil, zone, false)
		fields = append(fields, &discordgo.MessageEmbedField{
			Name:   fmt.Sprintf("%s Window", sMob.Name),
			Value:  winText,
			Inline: true,
		})
	}

	return &discordgo.MessageEmbed{
		Title:       title,
		Description: "**Last 5 known FATE statuses:**\n" + strings.Join(lines, "\n"),
		Color:       0x633ADA,
		Fields:      fields,
		Footer: &discordgo.MessageEmbedFooter{
			Text: zone.Name,
		},
	}, ""
}

func (b *Bot) executeFixmap(mobQuery, worldQuery string, inst uint8, beforeEpoch int64) string {
	mob, zone, okM := b.bundle.MatchSRankOrZone(mobQuery)
	if !okM {
		return fmt.Sprintf("No S-rank or zone matches `%s`.", mobQuery)
	}
	world, okW := b.bundle.MatchWorld(worldQuery)
	if !okW {
		return fmt.Sprintf("Unknown world `%s`.", worldQuery)
	}
	removed := b.engine.FixZoneMapping(world.WorldID, zone.TerritoryID, inst, beforeEpoch)
	if inst > 0 {
		return fmt.Sprintf("Deleted **%d** mapping points for **%s** (%s) on **%s** (Instance %d).", removed, mob.Name, zone.Name, world.Name, inst)
	}
	return fmt.Sprintf("Deleted **%d** mapping points for **%s** (%s) on **%s**.", removed, mob.Name, zone.Name, world.Name)
}

func (b *Bot) executeMaintMode(epoch int64, rawScope string) string {
	if epoch > 9_999_999_999 || epoch < 1_000_000_000 {
		return "Invalid `epoch` (must be Unix timestamp in seconds, 10 digits — e.g. `1796573869`)."
	}
	endedAt := time.Unix(epoch, 0).UTC()
	scope := strings.TrimSpace(rawScope)
	su := strings.ToUpper(scope)

	var region string
	var dcID uint16
	var worldID uint16
	scopeLabel := "Global (all worlds)"

	switch su {
	case "", "ALL", "GLOBAL":
		// global
	case "EU", "NA", "JP", "OCE":
		region = su
		scopeLabel = "Region " + su
	default:
		matchedDC := false
		for _, dc := range b.bundle.DataCenters {
			if strings.EqualFold(dc.Name, scope) {
				dcID = dc.DCID
				scopeLabel = "Data Center " + dc.Name
				matchedDC = true
				break
			}
		}
		if !matchedDC {
			w, ok := b.bundle.MatchWorld(scope)
			if !ok {
				return fmt.Sprintf("Unknown scope `%s` (use `ALL`, `EU`, `OCE`, `Light`, `Chaos`, `Materia`, or a world name).", scope)
			}
			worldID = w.WorldID
			scopeLabel = "World " + w.Name
		}
	}

	pruned := b.engine.RecordMaintenance(region, dcID, worldID, endedAt, "discord maintmode command")
	return fmt.Sprintf("🛠️ **Maintenance recorded** for **%s** at <t:%d:f> (<t:%d:R>).\nRemoved **%d** older mapping points and activated post-maintenance respawn windows.", scopeLabel, epoch, epoch, pruned)
}

func formatCycleWindow(win engine.CycleWindow, state *store.MobStateRecord, zone seed.Zone, hasFinalSpot bool) (string, int) {
	maintTag := ""
	if win.IsPostMaint {
		maintTag = " *(Post-Maint)*"
	}

	switch win.Phase {
	case engine.PhaseAlive:
		if state != nil {
			hpPct := 100.0
			if state.MaxHP > 0 {
				hpPct = math.Round((float64(state.CurrentHP)/float64(state.MaxHP))*1000.0) / 10.0
			}
			mx, my := zone.WorldToMap(state.LastWorldX, state.LastWorldY)
			return fmt.Sprintf("🟢 **ALIVE NOW** (%.1f%% HP, %d players) at `(%.1f, %.1f)`", hpPct, state.Players, mx, my), 0x22C55E
		}
		return "🟢 **ALIVE NOW**", 0x22C55E

	case engine.PhaseCooldown:
		col := 0x3B82F6
		if hasFinalSpot {
			col = 0x22C55E
		}
		return fmt.Sprintf("⏳ **Cooldown (%.1f%%)**%s\nOpens <t:%d:R>", win.ProgressPct, maintTag, win.MinOpenAt.Unix()), col

	case engine.PhaseOpen:
		col := 0xEAB308
		if hasFinalSpot {
			col = 0x22C55E
		}
		return fmt.Sprintf("🟡 **OPEN (%.1f%%)**%s\nMax <t:%d:R>", win.ProgressPct, maintTag, win.MaxOpenAt.Unix()), col

	case engine.PhaseCapped:
		return fmt.Sprintf("🔥 **CAPPED (100%%)**%s\nReady (max passed <t:%d:R>)", maintTag, win.MaxOpenAt.Unix()), 0x22C55E

	default:
		col := 0x64748B
		if hasFinalSpot {
			col = 0x22C55E
		}
		return "⚪ Unknown (no death timer yet)", col
	}
}

func (b *Bot) isAuthorizedAdmin(s *discordgo.Session, guildID, channelID, userID string, member *discordgo.Member) bool {
	if _, ok := b.cfg.AdminUserIDs[userID]; ok {
		return true
	}
	if member != nil {
		for _, rid := range member.Roles {
			if _, ok := b.cfg.AdminRoleIDs[rid]; ok {
				return true
			}
		}
		if (member.Permissions&discordgo.PermissionAdministrator) != 0 || (member.Permissions&discordgo.PermissionManageServer) != 0 {
			return true
		}
	}
	if guildID != "" && channelID != "" && userID != "" {
		perms, err := s.UserChannelPermissions(userID, channelID)
		if err == nil && ((perms&discordgo.PermissionAdministrator) != 0 || (perms&discordgo.PermissionManageServer) != 0) {
			return true
		}
	}
	return false
}

// Helpers for argument parsing (supports multi-word mob/zone names with or without quotes!)

func splitArgs(s string) []string {
	var args []string
	var cur strings.Builder
	inQuote := rune(0)
	for _, r := range s {
		switch {
		case inQuote != 0:
			if r == inQuote {
				inQuote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			inQuote = r
		case r == ' ' || r == '\t':
			if cur.Len() > 0 {
				args = append(args, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		args = append(args, cur.String())
	}
	return args
}

func parseMobWorldInstArgs(args []string) (string, string, uint8, bool) {
	if len(args) < 2 {
		return "", "", 0, false
	}
	inst := uint8(0)
	end := len(args)
	if n, err := strconv.Atoi(args[end-1]); err == nil && n >= 0 && n <= 6 && end >= 3 {
		inst = uint8(n)
		end--
	}
	worldQ := args[end-1]
	mobQ := strings.Join(args[:end-1], " ")
	return mobQ, worldQ, inst, mobQ != "" && worldQ != ""
}

func parseFixmapArgs(args []string) (string, string, uint8, int64, bool) {
	if len(args) < 2 {
		return "", "", 0, 0, false
	}
	end := len(args)
	var beforeEpoch int64
	var inst uint8

	// Check trailing epoch (> 1_000_000_000)
	if ts, err := strconv.ParseInt(args[end-1], 10, 64); err == nil && ts >= 1_000_000_000 && end >= 3 {
		beforeEpoch = ts
		end--
	}
	// Check trailing instance (0..6)
	if n, err := strconv.Atoi(args[end-1]); err == nil && n >= 0 && n <= 6 && end >= 3 {
		inst = uint8(n)
		end--
	}
	if end < 2 {
		return "", "", 0, 0, false
	}
	worldQ := args[end-1]
	mobQ := strings.Join(args[:end-1], " ")
	return mobQ, worldQ, inst, beforeEpoch, mobQ != "" && worldQ != ""
}

func optString(opts map[string]*discordgo.ApplicationCommandInteractionDataOption, key string) string {
	if o, ok := opts[key]; ok {
		return strings.TrimSpace(o.StringValue())
	}
	return ""
}

func optInt(opts map[string]*discordgo.ApplicationCommandInteractionDataOption, key string, fallback int64) int64 {
	if o, ok := opts[key]; ok {
		return o.IntValue()
	}
	return fallback
}

func interactionUserID(i *discordgo.InteractionCreate) string {
	if i.Member != nil && i.Member.User != nil {
		return i.Member.User.ID
	}
	if i.User != nil {
		return i.User.ID
	}
	return ""
}

func truncateChoice(s string) string {
	if len(s) <= 100 {
		return s
	}
	return s[:97] + "..."
}

func capitalizeFirst(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
