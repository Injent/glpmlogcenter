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
	operators, hasOperators := os.LookupEnv("OPERATOR_KEYS")
	ci, hasCI := os.LookupEnv("CI_KEYS")
	app, hasApp := os.LookupEnv("APP_SIGNING_KEY")
	if !hasOperators || !hasCI || !hasApp {
		const path = "data/local-credentials.json"
		content, err := os.ReadFile(path)
		switch {
		case err == nil:
			var local map[string]json.RawMessage
			if json.Unmarshal(content, &local) != nil || local == nil {
				return config, fmt.Errorf("%s must contain a JSON object", path)
			}
			if !hasOperators {
				operators = string(local["OPERATOR_KEYS"])
			}
			if !hasCI {
				ci = string(local["CI_KEYS"])
			}
			if !hasApp && local["APP_SIGNING_KEY"] != nil {
				if json.Unmarshal(local["APP_SIGNING_KEY"], &app) != nil {
					return config, fmt.Errorf("APP_SIGNING_KEY in %s must be a string", path)
				}
			}
		case !errors.Is(err, os.ErrNotExist):
			return config, fmt.Errorf("read local credentials: %w", err)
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

func parseKeys(name, value string, target *map[string]string) error {
	if value == "" {
		return fmt.Errorf("%s is required (set the environment variable or configure data/local-credentials.json)", name)
	}
	if err := json.Unmarshal([]byte(value), target); err != nil || len(*target) == 0 {
		return fmt.Errorf("%s must be a nonempty JSON object of names and bearer tokens", name)
	}
	return nil
}
