package config

import (
	"bufio"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	DCChaos   uint16 = 6
	DCLight   uint16 = 7
	DCMateria uint16 = 9
	DCShadow  uint16 = 12
)

// DCRoute holds Discord webhook URLs and role IDs for a single Data Center.
type DCRoute struct {
	DCID             uint16
	Name             string
	SRankWebhookURL  string
	SRankRoleID      string
	ExpansionRoles   map[uint8]string // 2=ARR, 3=HW, 4=StB, 5=ShB, 6=EW, 7=DT
	SSMinionRoleID   string           // Optional role ping on SS minion spawn
	TriggerFateURL   string           // Webhook for S-rank trigger FATEs (556, 831, 1259, 1862)
	SpecialFateURL   string           // Webhook for World Boss FATEs (1871, 1922)
	FateRoleByFateID map[uint32]string
}

type Config struct {
	SonarWSSURL        string
	DiscordToken       string
	DiscordGuildID     string
	CommandPrefix      string
	AdminUserIDs       map[string]struct{}
	AdminRoleIDs       map[string]struct{}
	DebugWebhookURL    string
	DebugOnlyMode      bool
	DBPath             string
	LegacyHuntsDBPath  string
	DataDir            string
	MapsDir            string
	RoutesByDC         map[uint16]DCRoute

	// Automatic maintenance monitor (is.xivup.com)
	XivupEnabled      bool
	XivupAutoApply    bool
	XivupURL          string
	XivupPollInterval time.Duration
	XivupCrashMinDown time.Duration

	// Silent Faloop backup S-rank death & undo ingestion
	FaloopEnabled     bool
	FaloopBaseURL     string
	FaloopStartupSync bool

	// Engine & webhook tuning
	LowHpKillRatio              float64
	CombatStaleTimeout          time.Duration
	AliveStaleTimeout           time.Duration
	SSSessionTimeout            time.Duration
	SnapRadiusWorld             float64
	WebhookEditDebounce         time.Duration
	FateEditDebounce            time.Duration
	NotifyFatesWhenWindowUnkown bool
}

func Load(envPath string) Config {
	if envPath == "" {
		envPath = ".env"
	}
	loadDotEnv(envPath)

	wssURL := firstEnv("SONAR_WSS_URL", "WEBSOCKET_URL")

	routes := map[uint16]DCRoute{
		DCLight: {
			DCID:            DCLight,
			Name:            "Light",
			SRankWebhookURL: firstEnv("LIGHT_WEBHOOK_URL", "WEBHOOK_URL"),
			SRankRoleID:     firstEnv("LIGHT_SRANK_ROLE_ID", "SRANK_ROLE_ID"),
			SSMinionRoleID:  os.Getenv("LIGHT_SS_MINION_ROLE_ID"),
			ExpansionRoles: map[uint8]string{
				2: os.Getenv("ARR_SRANK"),
				3: os.Getenv("HW_SRANK"),
				4: os.Getenv("SB_SRANK"),
				5: os.Getenv("SHB_SRANK"),
				6: os.Getenv("EW_SRANK"),
				7: os.Getenv("DT_SRANK"),
			},
			TriggerFateURL: os.Getenv("WEBHOOK_FATE_URL"),
			SpecialFateURL: os.Getenv("FATE_WEBHOOK_URL"),
			FateRoleByFateID: map[uint32]string{
				556:  os.Getenv("MINHOCAO_ROLE"),
				831:  os.Getenv("SENMURV_ROLE"),
				1259: os.Getenv("ORGHANA_ROLE"),
				1862: firstEnv("L_Sansheya_ROLE", "L_SANSHEYA_ROLE", "SANSHEYA_ROLE"),
				1871: os.Getenv("SERPENT_ROLE"),
				1922: os.Getenv("MASCOT_ROLE"),
			},
		},
		DCChaos: {
			DCID:            DCChaos,
			Name:            "Chaos",
			SRankWebhookURL: firstEnv("CHAOS_WEBHOOK_URL", "CWEBHOOK_URL"),
			SRankRoleID:     firstEnv("CHAOS_SRANK_ROLE_ID", "CSRANK_ROLE_ID"),
			SSMinionRoleID:  os.Getenv("CHAOS_SS_MINION_ROLE_ID"),
			ExpansionRoles: map[uint8]string{
				2: os.Getenv("C_ARR_SRANK"),
				3: os.Getenv("C_HW_SRANK"),
				4: os.Getenv("C_SB_SRANK"),
				5: os.Getenv("C_SHB_SRANK"),
				6: os.Getenv("C_EW_SRANK"),
				7: os.Getenv("C_DT_SRANK"),
			},
			TriggerFateURL: os.Getenv("C_WEBHOOK_FATE_URL"),
			SpecialFateURL: os.Getenv("C_FATE_WEBHOOK_URL"),
			FateRoleByFateID: map[uint32]string{
				556:  os.Getenv("C_MINHOCAO_ROLE"),
				831:  os.Getenv("C_SENMURV_ROLE"),
				1259: os.Getenv("C_ORGHANA_ROLE"),
				1862: firstEnv("C_Sansheya_ROLE", "C_SANSHEYA_ROLE"),
				1871: os.Getenv("C_SERPENT_ROLE"),
				1922: os.Getenv("C_MASCOT_ROLE"),
			},
		},
		DCShadow: {
			DCID:            DCShadow,
			Name:            "Shadow",
			SRankWebhookURL: firstEnv("SHADOW_WEBHOOK_URL", "SWEBHOOK_URL"),
			SRankRoleID:     firstEnv("SHADOW_SRANK_ROLE_ID", "SSRANK_ROLE_ID"),
			SSMinionRoleID:  os.Getenv("SHADOW_SS_MINION_ROLE_ID"),
			ExpansionRoles: map[uint8]string{
				2: os.Getenv("S_ARR_SRANK"),
				3: os.Getenv("S_HW_SRANK"),
				4: os.Getenv("S_SB_SRANK"),
				5: os.Getenv("S_SHB_SRANK"),
				6: os.Getenv("S_EW_SRANK"),
				7: os.Getenv("S_DT_SRANK"),
			},
			TriggerFateURL: os.Getenv("S_WEBHOOK_FATE_URL"),
			SpecialFateURL: os.Getenv("S_FATE_WEBHOOK_URL"),
			FateRoleByFateID: map[uint32]string{
				556:  os.Getenv("S_MINHOCAO_ROLE"),
				831:  os.Getenv("S_SENMURV_ROLE"),
				1259: os.Getenv("S_ORGHANA_ROLE"),
				1862: firstEnv("S_Sansheya_ROLE", "S_SANSHEYA_ROLE"),
				1871: os.Getenv("S_SERPENT_ROLE"),
				1922: os.Getenv("S_MASCOT_ROLE"),
			},
		},
		DCMateria: {
			DCID:            DCMateria,
			Name:            "Materia",
			SRankWebhookURL: firstEnv("MATERIA_WEBHOOK_URL", "MWEBHOOK_URL"),
			SRankRoleID:     firstEnv("MATERIA_SRANK_ROLE_ID", "MSRANK_ROLE_ID"),
			SSMinionRoleID:  os.Getenv("MATERIA_SS_MINION_ROLE_ID"),
			ExpansionRoles: map[uint8]string{
				2: os.Getenv("M_ARR_SRANK"),
				3: os.Getenv("M_HW_SRANK"),
				4: os.Getenv("M_SB_SRANK"),
				5: os.Getenv("M_SHB_SRANK"),
				6: os.Getenv("M_EW_SRANK"),
				7: os.Getenv("M_DT_SRANK"),
			},
			TriggerFateURL: os.Getenv("M_WEBHOOK_FATE_URL"),
			SpecialFateURL: os.Getenv("M_FATE_WEBHOOK_URL"),
			FateRoleByFateID: map[uint32]string{
				556:  os.Getenv("M_MINHOCAO_ROLE"),
				831:  os.Getenv("M_SENMURV_ROLE"),
				1259: os.Getenv("M_ORGHANA_ROLE"),
				1862: firstEnv("M_Sansheya_ROLE", "M_SANSHEYA_ROLE"),
				1871: os.Getenv("M_SERPENT_ROLE"),
				1922: os.Getenv("M_MASCOT_ROLE"),
			},
		},
	}

	return Config{
		SonarWSSURL:                 wssURL,
		DiscordToken:                strings.TrimSpace(os.Getenv("DISCORD_TOKEN")),
		DiscordGuildID:              strings.TrimSpace(os.Getenv("DISCORD_GUILD_ID")),
		CommandPrefix:               envOr("COMMAND_PREFIX", "!"),
		AdminUserIDs:                parseCSVSet(os.Getenv("ADMIN_USER_IDS")),
		AdminRoleIDs:                parseCSVSet(os.Getenv("ADMIN_ROLE_IDS")),
		DebugWebhookURL:             strings.TrimSpace(os.Getenv("DEBUG_URL")),
		DebugOnlyMode:               envBoolOr("DEBUG_ONLY_MODE", false),
		DBPath:                      envOr("DB_PATH", "./huntme-discord.db"),
		LegacyHuntsDBPath:           strings.TrimSpace(os.Getenv("LEGACY_HUNTS_DB_PATH")),
		DataDir:                     envOr("DATA_DIR", "./data"),
		MapsDir:                     envOr("MAPS_DIR", "./assets/maps"),
		RoutesByDC:                  routes,
		XivupEnabled:                envBoolOr("XIVUP_ENABLED", true),
		XivupAutoApply:              envBoolOr("XIVUP_AUTO_APPLY", true),
		XivupURL:                    envOr("XIVUP_URL", "https://is.xivup.com/v2indexdata"),
		XivupPollInterval:           envDurationOr("XIVUP_POLL_INTERVAL", 120*time.Second),
		XivupCrashMinDown:           envDurationOr("XIVUP_CRASH_MIN_DOWN", 3*time.Minute),
		FaloopEnabled:               envBoolOr("FALOOP_ENABLED", true),
		FaloopBaseURL:               envOr("FALOOP_BASE_URL", "https://faloop.app"),
		FaloopStartupSync:           envBoolOr("FALOOP_STARTUP_SYNC", true),
		LowHpKillRatio:              0.005,
		CombatStaleTimeout:          20 * time.Second,
		AliveStaleTimeout:           15 * time.Minute,
		SSSessionTimeout:            30 * time.Minute,
		SnapRadiusWorld:             35.0,
		WebhookEditDebounce:         2500 * time.Millisecond,
		FateEditDebounce:            4000 * time.Millisecond,
		NotifyFatesWhenWindowUnkown: envBoolOr("NOTIFY_FATES_WHEN_WINDOW_UNKNOWN", false),
	}
}

// EnableDebugOnly forces every configured webhook route to post exclusively to DEBUG_URL
// and isolates SQLite persistence to ./huntme-discord-test.db (when using the default DB path).
func (c *Config) EnableDebugOnly() error {
	if strings.TrimSpace(c.DebugWebhookURL) == "" {
		return fmt.Errorf("DEBUG_URL is empty: cannot start in debug-only mode without DEBUG_URL")
	}
	c.DebugOnlyMode = true
	for dcID, r := range c.RoutesByDC {
		if r.SRankWebhookURL != "" {
			r.SRankWebhookURL = c.DebugWebhookURL
		}
		if r.TriggerFateURL != "" {
			r.TriggerFateURL = c.DebugWebhookURL
		}
		if r.SpecialFateURL != "" {
			r.SpecialFateURL = c.DebugWebhookURL
		}
		c.RoutesByDC[dcID] = r
	}
	if c.DBPath == "" || c.DBPath == "./huntme-discord.db" {
		c.DBPath = "./huntme-discord-test.db"
	}
	return nil
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envBoolOr(key string, fallback bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fallback
	}
	return b
}

func envDurationOr(key string, fallback time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return fallback
	}
	return d
}

func parseCSVSet(raw string) map[string]struct{} {
	out := make(map[string]struct{})
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		if p != "" {
			out[p] = struct{}{}
		}
	}
	return out
}

func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if key != "" && os.Getenv(key) == "" {
			_ = os.Setenv(key, val)
		}
	}
	if err := sc.Err(); err != nil {
		slog.Warn("error reading .env file", "path", path, "err", err)
	}
}
