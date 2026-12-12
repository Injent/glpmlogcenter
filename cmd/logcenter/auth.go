package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"logcenter/internal/diagnostics"
)

func authConfig() (diagnostics.Config, error) {
	config := diagnostics.Config{AppIssuer: env("APP_TOKEN_ISSUER", "glpm")}
	if raw, ok := os.LookupEnv("LOGCENTER_CREDENTIALS"); ok {
		var keys struct {
			Operators map[string]string `json:"OPERATOR_KEYS"`
			CI        map[string]string `json:"CI_KEYS"`
			Signing   string            `json:"APP_SIGNING_KEY"`
		}
		if json.Unmarshal([]byte(raw), &keys) != nil || len(keys.Operators) == 0 ||
			len(keys.CI) == 0 || len(keys.Signing) < 32 {
			return config, errors.New("LOGCENTER_CREDENTIALS requires OPERATOR_KEYS, CI_KEYS and APP_SIGNING_KEY")
		}
		config.OperatorKeys = keys.Operators
		config.CIKeys = keys.CI
		config.AppSigningKey = []byte(keys.Signing)
		return config, nil
	}
	operators, hasOperators := os.LookupEnv("OPERATOR_KEYS")
	ci, hasCI := os.LookupEnv("CI_KEYS")
	app, hasApp := os.LookupEnv("APP_SIGNING_KEY")
	if !hasOperators || !hasCI || !hasApp {
		local, err := readLocalSettings()
		if err != nil {
			return config, err
		}
		if !hasOperators {
			operators = string(local["OPERATOR_KEYS"])
		}
		if !hasCI {
			ci = string(local["CI_KEYS"])
		}
		if !hasApp {
			var err error
			app, err = local.text("APP_SIGNING_KEY")
			if err != nil {
				return config, err
			}
		}
	}
	if err := parseKeys("OPERATOR_KEYS", operators, &config.OperatorKeys); err != nil {
		return config, err
	}
	if err := parseKeys("CI_KEYS", ci, &config.CIKeys); err != nil {
		return config, err
	}
	if len(app) < 32 {
		return config, errors.New("APP_SIGNING_KEY must be at least 32 bytes")
	}
	config.AppSigningKey = []byte(app)
	return config, nil
}

const localSettingsPath = "data/local-credentials.json"

type localSettings map[string]json.RawMessage

func readLocalSettings() (localSettings, error) {
	content, err := os.ReadFile(localSettingsPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read local settings: %w", err)
	}
	var local localSettings
	if json.Unmarshal(content, &local) != nil || local == nil {
		return nil, fmt.Errorf("%s must contain a JSON object", localSettingsPath)
	}
	return local, nil
}

func (s localSettings) text(key string) (string, error) {
	var value string
	if raw := s[key]; raw != nil && json.Unmarshal(raw, &value) != nil {
		return "", fmt.Errorf("%s in %s must be a string", key, localSettingsPath)
	}
	return value, nil
}

func parseKeys(name, value string, target *map[string]string) error {
	if value == "" {
		return fmt.Errorf("%s is required (set the environment variable or configure data/local-credentials.json)", name)
	}
	if err := json.Unmarshal([]byte(value), target); err != nil || len(*target) == 0 {
		return fmt.Errorf("%s must be a nonempty JSON object of names and bearer tokens", name)
	}
	return nil
}
