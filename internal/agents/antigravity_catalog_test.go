package agents

import "testing"

func TestParseAntigravityHubCatalogPayload(t *testing.T) {
	payload := []byte(`{
		"cascadeModelConfigData": {
			"clientModelConfigs": [
				{"label": "Old Disabled", "modelId": "disabled-1", "disabled": true},
				{"label": "Gemini 2.5 Flash", "modelOrAlias": {"model": "gemini-2.5-flash"}},
				{"label": "Claude Sonnet 4.5", "modelId": "claude-sonnet-4-5"}
			],
			"clientModelSorts": [
				{"groups": [{"modelLabels": ["Claude Sonnet 4.5", "Gemini 2.5 Flash"]}]}
			]
		}
	}`)
	models := ParseAntigravityHubCatalogPayload(payload)
	if len(models) != 2 {
		t.Fatalf("expected 2 enabled models, got %d: %+v", len(models), models)
	}
	if models[0].ID != "claude-sonnet-4-5" || !models[0].Default {
		t.Fatalf("expected sorted default claude-sonnet-4-5 first, got %+v", models[0])
	}
	if models[1].ID != "gemini-2.5-flash" || models[1].Default {
		t.Fatalf("expected gemini-2.5-flash second, got %+v", models[1])
	}
}

func TestAntigravityPlaceholderAndDSHEnvelope(t *testing.T) {
	payload := []byte(`{
		"cascadeModelConfigData": {
			"clientModelConfigs": [
				{"modelId": "MODEL_PLACEHOLDER_M556", "tagTitle": "New", "description": "Fast reasoning"}
			]
		}
	}`)
	models := ParseAntigravityHubCatalogPayload(payload)
	if len(models) != 1 {
		t.Fatalf("expected 1 model, got %d", len(models))
	}
	if models[0].Label != "Gemini Helium (Low)" || models[0].Tag != "New" || models[0].PlaceholderID != "MODEL_PLACEHOLDER_M556" {
		t.Fatalf("unexpected placeholder model info: %+v", models[0])
	}

	// DSH nested event envelope + plain string content
	line := `{"event":{"type":"assistant","data":{"message":{"content":"hello from dsh"}}}}`
	if got := extractStreamText(line); got != "hello from dsh\n" {
		t.Fatalf("extractStreamText nested DSH = %q", got)
	}
}
