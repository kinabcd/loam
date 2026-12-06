package webui

import (
	"cmp"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/kinabcd/loam/gateway"
	"github.com/kinabcd/loam/oneshot"
)

// providerTypes are the provider types a provider can be set to.
var providerTypes = []string{"anthropic", "openai", "google", "openai-compat"}

// newAgentName is the name a new agent starts with.
const newAgentName = "New Agent"

// agentSummary is one agent in the agent list.
type agentSummary struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Model     string `json:"model"`
	Workspace string `json:"workspace"`
}

// handleAgents lists the agents, sorted by name.
func (s *server) handleAgents(w http.ResponseWriter, r *http.Request) {
	agents := []agentSummary{}
	for _, ga := range s.gw.Agents() {
		ac, _ := s.gw.AgentConfig(ga.ID)
		agents = append(agents, agentSummary{ID: ga.ID, Name: ga.Name, Model: ac.Model, Workspace: ac.Workspace})
	}
	slices.SortFunc(agents, func(a, b agentSummary) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.ID, b.ID))
	})
	writeJSON(w, http.StatusOK, map[string]any{"agents": agents})
}

// handleCreateAgent adds an agent with default settings and returns its
// info.
func (s *server) handleCreateAgent(w http.ResponseWriter, r *http.Request) {
	id, err := s.gw.AddAgent(gateway.GatewayAgentConfig{Name: newAgentName})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.notifyAgents()
	ga, ok := s.agentByID(id)
	if !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+id)
		return
	}
	writeJSON(w, http.StatusCreated, s.agentInfo(ga))
}

// handleDeleteAgent removes an agent, leaving its files on disk.
func (s *server) handleDeleteAgent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("agent")
	if _, ok := s.agentByID(id); !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+id)
		return
	}
	if err := s.gw.RemoveAgent(id); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.notifyAgents()
	w.WriteHeader(http.StatusNoContent)
}

// modelView is one model of a provider; nil values leave the provider's own
// default in effect.
type modelView struct {
	Name            string                  `json:"name"`
	ID              string                  `json:"id"`
	ContextWindow   int                     `json:"context_window"`
	MaxImages       int                     `json:"max_images"`
	Temperature     *float64                `json:"temperature"`
	TopP            *float64                `json:"top_p"`
	MaxOutputTokens *int                    `json:"max_output_tokens"`
	Thinking        *oneshot.ThinkingConfig `json:"thinking"`
}

// providerView is one provider. The API key is never sent to the browser.
// The timeouts are in seconds; 0 means the default.
type providerView struct {
	Name            string      `json:"name"`
	Type            string      `json:"type"`
	BaseURL         string      `json:"base_url"`
	HasAPIKey       bool        `json:"has_api_key"`
	ResponseTimeout int         `json:"response_timeout"`
	IdleTimeout     int         `json:"idle_timeout"`
	Models          []modelView `json:"models"`
}

func providerViewOf(name string, pc oneshot.ProviderConfig) providerView {
	models := make([]modelView, 0, len(pc.Models))
	for mName, m := range pc.Models {
		models = append(models, modelView{
			Name:            mName,
			ID:              m.ID,
			ContextWindow:   m.ContextWindow,
			MaxImages:       m.MaxImages,
			Temperature:     m.Temperature,
			TopP:            m.TopP,
			MaxOutputTokens: m.MaxOutputTokens,
			Thinking:        m.Thinking,
		})
	}
	slices.SortFunc(models, func(a, b modelView) int { return strings.Compare(a.Name, b.Name) })
	return providerView{
		Name:            name,
		Type:            pc.Type,
		BaseURL:         pc.BaseURL,
		HasAPIKey:       pc.APIKey != "",
		ResponseTimeout: pc.ResponseTimeout,
		IdleTimeout:     pc.IdleTimeout,
		Models:          models,
	}
}

// handleProviders lists the providers with the types one can be set to and
// the default timeouts, in seconds.
func (s *server) handleProviders(w http.ResponseWriter, r *http.Request) {
	providers := []providerView{}
	for name, pc := range s.gw.Providers() {
		providers = append(providers, providerViewOf(name, pc))
	}
	slices.SortFunc(providers, func(a, b providerView) int { return cmp.Compare(a.Name, b.Name) })
	writeJSON(w, http.StatusOK, map[string]any{
		"providers":                providers,
		"types":                    providerTypes,
		"default_response_timeout": int(oneshot.DefaultResponseTimeout.Seconds()),
		"default_idle_timeout":     int(oneshot.DefaultIdleTimeout.Seconds()),
	})
}

// handleCreateProvider adds a provider called name with default settings and
// no models, and returns it.
func (s *server) handleCreateProvider(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body: "+err.Error())
		return
	}
	name := strings.TrimSpace(body.Name)
	if _, ok := s.gw.Providers()[name]; ok {
		writeError(w, http.StatusConflict, "provider already exists: "+name)
		return
	}
	pc := oneshot.ProviderConfig{Type: providerTypes[0]}
	if err := s.gw.SetProvider(name, pc); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, providerViewOf(name, pc))
}

// handleSetProvider saves a provider, adding it when it is new, and returns
// it. A body without api_key keeps the saved key.
func (s *server) handleSetProvider(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var body struct {
		Type            string      `json:"type"`
		BaseURL         string      `json:"base_url"`
		APIKey          *string     `json:"api_key"`
		ResponseTimeout int         `json:"response_timeout"`
		IdleTimeout     int         `json:"idle_timeout"`
		Models          []modelView `json:"models"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body: "+err.Error())
		return
	}
	if body.ResponseTimeout < 0 || body.IdleTimeout < 0 {
		writeError(w, http.StatusBadRequest, "timeouts must not be negative")
		return
	}
	pc := oneshot.ProviderConfig{
		Type:            body.Type,
		BaseURL:         strings.TrimSpace(body.BaseURL),
		APIKey:          s.gw.Providers()[name].APIKey,
		Models:          make(map[string]oneshot.ModelConfig, len(body.Models)),
		ResponseTimeout: body.ResponseTimeout,
		IdleTimeout:     body.IdleTimeout,
	}
	if body.APIKey != nil {
		pc.APIKey = *body.APIKey
	}
	for _, m := range body.Models {
		mName := strings.TrimSpace(m.Name)
		if _, dup := pc.Models[mName]; dup {
			writeError(w, http.StatusBadRequest, "duplicate model name: "+mName)
			return
		}
		pc.Models[mName] = oneshot.ModelConfig{
			ID:              strings.TrimSpace(m.ID),
			ContextWindow:   m.ContextWindow,
			MaxImages:       m.MaxImages,
			Temperature:     m.Temperature,
			TopP:            m.TopP,
			MaxOutputTokens: m.MaxOutputTokens,
			Thinking:        m.Thinking,
		}
	}
	if err := s.gw.SetProvider(name, pc); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, providerViewOf(name, pc))
}

// handleDeleteProvider removes a provider no agent uses.
func (s *server) handleDeleteProvider(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := s.gw.Providers()[name]; !ok {
		writeError(w, http.StatusNotFound, "provider not found: "+name)
		return
	}
	if err := s.gw.RemoveProvider(name); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
