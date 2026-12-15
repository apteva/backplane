package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// Auto is intentionally distinct from the catalog default. It leaves Core's
// pace decisions and provider defaults intact.
func checkReasoning(value any) (string, error) {
	switch value {
	case "auto", "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "persistent":
		return value.(string), nil
	}
	return "", fmt.Errorf("invalid reasoning: use auto or a supported reasoning level from agents_models")
}

func configuredReasoning(config string) string {
	var saved struct {
		Reasoning string `json:"reasoning"`
	}
	if json.Unmarshal([]byte(config), &saved) != nil || saved.Reasoning == "" {
		return "auto"
	}
	return saved.Reasoning
}

func checkModelReasoning(provider, model, effort string, caps ProviderModelCapabilities) error {
	if effort == "auto" {
		return nil
	}
	switch provider {
	case "openai-codex", "openai", "grok-build", "anthropic", "opencode-go", "xai":
	default:
		return fmt.Errorf("%s does not support a reasoning override; use auto", provider)
	}
	for _, level := range caps.SupportedReasoningLevels {
		if level.Effort == effort {
			return nil
		}
	}
	if len(caps.SupportedReasoningLevels) == 0 {
		switch effort {
		case "low", "medium", "high":
			return nil
		case "none", "minimal", "xhigh":
			if provider != "anthropic" {
				return nil
			}
		}
	}
	return fmt.Errorf("reasoning %q is unavailable for %s on %s; select a supported level or use auto", effort, model, provider)
}

// Consult the same project-scoped connection used by the agent. Its saved
// capabilities normally cover only the shared tiers, not per-agent models.
func applyAgentReasoning(ctx context.Context, pool []ProviderInfo, providers []map[string]any, selected, model, effort string) error {
	if effort == "auto" {
		return nil
	}
	for _, info := range pool {
		if providerKeyFromName(info.Type) != selected {
			continue
		}
		if model == "" {
			model = info.ModelLarge
		}
		if err := validateProviderModel(pool, selected, model); err != nil {
			return err
		}
		caps := info.ModelCapabilities[model]
		if len(caps.SupportedReasoningLevels) == 0 && info.reasoningCatalog != nil && (selected == openAICodexAuthProvider || selected == integrationGrokBuildSlug || selected == "xai") {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			models, err := info.reasoningCatalog(ctx)
			if err != nil {
				return fmt.Errorf("could not verify reasoning levels for %s; retry when the catalog is available or use auto", model)
			}
			found := false
			for _, candidate := range models {
				if candidate.ID == model {
					caps = candidate.Capabilities
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("model %q is unavailable on %s", model, selected)
			}
		}
		if err := checkModelReasoning(selected, model, effort, caps); err != nil {
			return err
		}
		// Never use caller-supplied capabilities as the basis for validation.
		if len(caps.SupportedReasoningLevels) > 0 {
			for _, provider := range providers {
				if provider["name"] != selected {
					continue
				}
				merged := map[string]ProviderModelCapabilities{}
				for name, c := range info.ModelCapabilities {
					merged[name] = c
				}
				merged[model] = caps
				provider["model_capabilities"] = merged
			}
		}
		return nil
	}
	return fmt.Errorf("choose a provider before setting reasoning")
}

// Keep the verified capabilities with the saved provider, just like a live
// config update does. Starting a stopped agent must not need a catalog call.
func prepareInitialReasoning(ctx context.Context, pool []ProviderInfo, config map[string]any, selected, model, effort string) error {
	if effort == "auto" {
		return nil
	}
	rows, _ := config["providers"].([]any)
	target := map[string]any{"name": selected}
	found := false
	for _, row := range rows {
		if p, ok := row.(map[string]any); ok && p["name"] == selected {
			target = p
			found = true
			break
		}
	}
	if err := applyAgentReasoning(ctx, pool, []map[string]any{target}, selected, model, effort); err != nil {
		return err
	}
	if !found && target["model_capabilities"] != nil {
		config["providers"] = append(rows, target)
	}
	return nil
}

// The live connection takes precedence. Only supplement the exact pinned
// model, never another provider's catalog or the shared connection.
func restoreReasoningCapabilities(providers, saved []map[string]any, selected, model string) {
	if model == "" {
		return
	}
	for _, row := range providers {
		if row["name"] != selected {
			continue
		}
		current, _ := row["model_capabilities"].(map[string]ProviderModelCapabilities)
		if len(current[model].SupportedReasoningLevels) > 0 {
			return
		}
		for _, previous := range saved {
			if previous["name"] != selected {
				continue
			}
			caps := runtimeModelCapabilities(previous)
			if len(caps[model].SupportedReasoningLevels) == 0 {
				continue
			}
			merged := map[string]ProviderModelCapabilities{}
			for id, c := range current {
				merged[id] = c
			}
			merged[model] = caps[model]
			row["model_capabilities"] = merged
			return
		}
	}
}
