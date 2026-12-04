package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// BootConfig holds static process-level settings read once on startup.
type BootConfig struct {
	HTTPListenAddr       string
	StorageDriver        string // "postgres" | "sqlite"
	DatabaseURL          string
	AutoMigrate          bool
	BootstrapConfigFile  string
	BootstrapConfigJSON  string
	BootstrapOverwrite   bool
	TelemetryExporter    string // "otlp" | "prometheus" | "statsd" | "none"
	OTLPEndpoint         string
	StatsDAddr           string
	LogLevel             string
	ServiceName          string
	ServiceVersion       string
}

// LoadBootConfig reads static startup configuration from environment variables.
func LoadBootConfig() (BootConfig, error) {
	cfg := BootConfig{
		HTTPListenAddr:      envOr("HTTP_LISTEN_ADDR", ":8080"),
		StorageDriver:       strings.ToLower(envOr("STORAGE_DRIVER", "postgres")),
		DatabaseURL:         strings.TrimSpace(os.Getenv("DATABASE_URL")),
		AutoMigrate:         envBoolOr("AUTO_MIGRATE", true),
		BootstrapConfigFile: strings.TrimSpace(os.Getenv("BOOTSTRAP_CONFIG_FILE")),
		BootstrapConfigJSON: strings.TrimSpace(os.Getenv("BOOTSTRAP_CONFIG_JSON")),
		BootstrapOverwrite:  envBoolOr("BOOTSTRAP_OVERWRITE", false),
		TelemetryExporter:   strings.ToLower(envOr("TELEMETRY_EXPORTER", "none")),
		OTLPEndpoint:        strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")),
		StatsDAddr:          strings.TrimSpace(os.Getenv("STATSD_ADDR")),
		LogLevel:            strings.ToLower(envOr("LOG_LEVEL", "info")),
		ServiceName:         envOr("SERVICE_NAME", "wilma-hub"),
		ServiceVersion:      envOr("SERVICE_VERSION", "dev"),
	}
	if cfg.DatabaseURL == "" {
		return cfg, fmt.Errorf("DATABASE_URL is required")
	}
	switch cfg.StorageDriver {
	case "postgres", "sqlite":
	default:
		return cfg, fmt.Errorf("unsupported STORAGE_DRIVER %q (must be postgres or sqlite)", cfg.StorageDriver)
	}
	switch cfg.TelemetryExporter {
	case "otlp", "prometheus", "statsd", "none":
	default:
		return cfg, fmt.Errorf("unsupported TELEMETRY_EXPORTER %q (must be otlp, prometheus, statsd, or none)", cfg.TelemetryExporter)
	}
	return cfg, nil
}

// ResolveEnv resolves a secret or credential value referenced by environment variable name.
// It never treats raw secrets as literals unless prefixed with "literal:" (for tests only).
func ResolveEnv(envName string) (string, error) {
	name := strings.TrimSpace(envName)
	if name == "" {
		return "", nil
	}
	if strings.HasPrefix(name, "literal:") {
		return strings.TrimPrefix(name, "literal:"), nil
	}
	val := strings.TrimSpace(os.Getenv(name))
	if val == "" {
		return "", fmt.Errorf("environment variable %q is unset or empty", name)
	}
	return val, nil
}

// RuntimeConfig is stored in the Store and hot-reloaded without restarting the service.
type RuntimeConfig struct {
	Languages                 []string `json:"languages" yaml:"languages"`
	Timezone                  string   `json:"timezone" yaml:"timezone"`
	PreserveFinnishTerms      bool     `json:"preserve_finnish_terms" yaml:"preserve_finnish_terms"`
	LLMBaseURL                string   `json:"llm_base_url" yaml:"llm_base_url"`
	LLMAPIKeyEnv              string   `json:"llm_api_key_env" yaml:"llm_api_key_env"`
	DecisionModel             string   `json:"decision_model" yaml:"decision_model"`
	FlashModel                string   `json:"flash_model" yaml:"flash_model"`
	TranslationModel          string   `json:"translation_model" yaml:"translation_model"`
	ThinkingModel             string   `json:"thinking_model" yaml:"thinking_model"`
	TranslateAllMessages      bool     `json:"translate_all_messages" yaml:"translate_all_messages"`
	TranslationPromptExtra    string   `json:"translation_prompt_extra" yaml:"translation_prompt_extra"`
	MonthlyReportPromptExtra  string   `json:"monthly_report_prompt_extra" yaml:"monthly_report_prompt_extra"`
	SyncCrons                 []string `json:"sync_crons" yaml:"sync_crons"`
	DailyDigestCrons          []string `json:"daily_digest_crons" yaml:"daily_digest_crons"`
	MonthlyReportRule         string   `json:"monthly_report_rule" yaml:"monthly_report_rule"`
	AlertOnUnexplainedAbsence bool     `json:"alert_on_unexplained_absence" yaml:"alert_on_unexplained_absence"`
	AlertOnSameDaySchedChange bool     `json:"alert_on_same_day_schedule_change" yaml:"alert_on_same_day_schedule_change"`
	AlertOnHighUrgencyMessage bool     `json:"alert_on_high_urgency_message" yaml:"alert_on_high_urgency_message"`
	AlertOnNewGrade           bool     `json:"alert_on_new_grade" yaml:"alert_on_new_grade"`
	DocumentsDir              string   `json:"documents_dir" yaml:"documents_dir"`
	DocumentsPathTemplate     string   `json:"documents_path_template" yaml:"documents_path_template"`
	ExportBulletinPDFs        bool     `json:"export_bulletin_pdfs" yaml:"export_bulletin_pdfs"`
	ExportPrintouts           bool     `json:"export_printouts" yaml:"export_printouts"`
	ExportDomainGauges        bool     `json:"export_domain_gauges" yaml:"export_domain_gauges"`
}

// DefaultRuntimeConfig returns sensible, generic defaults with zero PII.
func DefaultRuntimeConfig() RuntimeConfig {
	return RuntimeConfig{
		Languages:                 []string{"en"},
		Timezone:                  "Europe/Helsinki",
		PreserveFinnishTerms:      true,
		LLMBaseURL:                "http://litellm:4000/v1",
		LLMAPIKeyEnv:              "LLM_API_KEY",
		DecisionModel:             "gemini-3.5-flash-lite",
		FlashModel:                "gemini-3.8-flash",
		TranslationModel:          "",
		ThinkingModel:             "gemini-4-argon",
		TranslateAllMessages:      true,
		SyncCrons:                 []string{"*/30 6-21 * * *", "0 2 * * *"},
		DailyDigestCrons:          []string{"30 18 * * *"},
		MonthlyReportRule:         "day-1 09:00",
		AlertOnUnexplainedAbsence: true,
		AlertOnSameDaySchedChange: true,
		AlertOnHighUrgencyMessage: true,
		AlertOnNewGrade:           false,
		DocumentsPathTemplate:     "{student_slug}/{date}_{kind}_{title_slug}.pdf",
		ExportBulletinPDFs:        true,
		ExportPrintouts:           true,
		ExportDomainGauges:        true,
	}
}

// EffectiveTranslationModel returns TranslationModel if configured, otherwise FlashModel.
func (c RuntimeConfig) EffectiveTranslationModel() string {
	if strings.TrimSpace(c.TranslationModel) != "" {
		return strings.TrimSpace(c.TranslationModel)
	}
	return strings.TrimSpace(c.FlashModel)
}

// DefaultLanguage returns the primary configured target language (or "en").
func (c RuntimeConfig) DefaultLanguage() string {
	for _, l := range c.Languages {
		if t := strings.TrimSpace(strings.ToLower(l)); t != "" {
			return t
		}
	}
	return "en"
}

// Normalize fills empty slices/fields with defaults.
func (c RuntimeConfig) Normalize() RuntimeConfig {
	def := DefaultRuntimeConfig()
	if len(c.Languages) == 0 {
		c.Languages = def.Languages
	} else {
		seen := make(map[string]struct{}, len(c.Languages))
		clean := make([]string, 0, len(c.Languages))
		for _, l := range c.Languages {
			l = strings.ToLower(strings.TrimSpace(l))
			if l == "" {
				continue
			}
			if _, ok := seen[l]; !ok {
				seen[l] = struct{}{}
				clean = append(clean, l)
			}
		}
		if len(clean) == 0 {
			clean = def.Languages
		}
		c.Languages = clean
	}
	if strings.TrimSpace(c.Timezone) == "" {
		c.Timezone = def.Timezone
	}
	if strings.TrimSpace(c.DocumentsPathTemplate) == "" {
		c.DocumentsPathTemplate = def.DocumentsPathTemplate
	}
	return c
}

// BootstrapAccount represents a Wilma Account seed in bootstrap YAML/JSON.
type BootstrapAccount struct {
	ID            string `json:"id" yaml:"id"`
	Label         string `json:"label" yaml:"label"`
	BaseURL       string `json:"base_url" yaml:"base_url"`
	BaseURLEnv    string `json:"base_url_env" yaml:"base_url_env"`
	Username      string `json:"username" yaml:"username"`
	UsernameEnv   string `json:"username_env" yaml:"username_env"`
	PasswordEnv   string `json:"password_env" yaml:"password_env"`
	TOTPSecretEnv string `json:"totp_secret_env" yaml:"totp_secret_env"`
	MarkReadOnAck bool   `json:"mark_read_on_ack" yaml:"mark_read_on_ack"`
	Enabled       *bool  `json:"enabled" yaml:"enabled"`
}

// BootstrapDeliveryTarget represents a Delivery Target seed in bootstrap YAML/JSON.
type BootstrapDeliveryTarget struct {
	ID                    string   `json:"id" yaml:"id"`
	Kind                  string   `json:"kind" yaml:"kind"`
	Name                  string   `json:"name" yaml:"name"`
	DestinationID         string   `json:"destination_id" yaml:"destination_id"`
	TokenEnv              string   `json:"token_env" yaml:"token_env"`
	Language              string   `json:"language" yaml:"language"`
	AuthorizedUserIDs     []string `json:"authorized_user_ids" yaml:"authorized_user_ids"`
	StudentIDs            []string `json:"student_ids" yaml:"student_ids"`
	ReceiveDailyDigest    *bool    `json:"receive_daily_digest" yaml:"receive_daily_digest"`
	ReceiveUrgentAlerts   *bool    `json:"receive_urgent_alerts" yaml:"receive_urgent_alerts"`
	ReceiveMonthlyReports *bool    `json:"receive_monthly_reports" yaml:"receive_monthly_reports"`
	QuietHoursStart       string   `json:"quiet_hours_start" yaml:"quiet_hours_start"`
	QuietHoursEnd         string   `json:"quiet_hours_end" yaml:"quiet_hours_end"`
	InteractivePolling    *bool    `json:"interactive_polling" yaml:"interactive_polling"`
	Enabled               *bool    `json:"enabled" yaml:"enabled"`
}

// BootstrapStudentOverride lets operators attach optional metadata (nickname, school address, commute tag)
// keyed by student_number during bootstrap.
type BootstrapStudentOverride struct {
	StudentNumber  string `json:"student_number" yaml:"student_number"`
	Nickname       string `json:"nickname" yaml:"nickname"`
	SchoolLabel    string `json:"school_label" yaml:"school_label"`
	SchoolAddress  string `json:"school_address" yaml:"school_address"`
	CommuteTag     string `json:"commute_tag" yaml:"commute_tag"`
	GradeScaleHint string `json:"grade_scale_hint" yaml:"grade_scale_hint"`
}

// BootstrapConfig is the optional declarative seed loaded on boot.
type BootstrapConfig struct {
	Runtime          *RuntimeConfig             `json:"runtime" yaml:"runtime"`
	Accounts         []BootstrapAccount         `json:"accounts" yaml:"accounts"`
	DeliveryTargets  []BootstrapDeliveryTarget  `json:"delivery_targets" yaml:"delivery_targets"`
	StudentOverrides []BootstrapStudentOverride `json:"student_overrides" yaml:"student_overrides"`
}

// LoadBootstrapConfig reads either BOOTSTRAP_CONFIG_FILE (YAML/JSON) or BOOTSTRAP_CONFIG_JSON.
func LoadBootstrapConfig(boot BootConfig) (*BootstrapConfig, error) {
	var raw []byte
	var err error
	switch {
	case boot.BootstrapConfigFile != "":
		raw, err = os.ReadFile(boot.BootstrapConfigFile)
		if err != nil {
			return nil, fmt.Errorf("read BOOTSTRAP_CONFIG_FILE %q: %w", boot.BootstrapConfigFile, err)
		}
	case boot.BootstrapConfigJSON != "":
		raw = []byte(boot.BootstrapConfigJSON)
	default:
		return nil, nil
	}

	var cfg BootstrapConfig
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "{") {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, fmt.Errorf("parse bootstrap JSON: %w", err)
		}
	} else {
		if err := yaml.Unmarshal(raw, &cfg); err != nil {
			return nil, fmt.Errorf("parse bootstrap YAML: %w", err)
		}
	}

	// Resolve optional non-secret env indirections (e.g. base_url_env, username_env).
	for i := range cfg.Accounts {
		if cfg.Accounts[i].BaseURL == "" && cfg.Accounts[i].BaseURLEnv != "" {
			v, err := ResolveEnv(cfg.Accounts[i].BaseURLEnv)
			if err != nil {
				return nil, fmt.Errorf("account %q base_url_env: %w", cfg.Accounts[i].ID, err)
			}
			cfg.Accounts[i].BaseURL = v
		}
		if cfg.Accounts[i].Username == "" && cfg.Accounts[i].UsernameEnv != "" {
			v, err := ResolveEnv(cfg.Accounts[i].UsernameEnv)
			if err != nil {
				return nil, fmt.Errorf("account %q username_env: %w", cfg.Accounts[i].ID, err)
			}
			cfg.Accounts[i].Username = v
		}
	}
	return &cfg, nil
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
