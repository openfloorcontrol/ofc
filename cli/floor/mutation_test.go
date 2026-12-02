package floor

import (
	"strings"
	"testing"

	"github.com/openfloorcontrol/ofc/blueprint"
	"github.com/openfloorcontrol/ofc/furniture"
)

func mutationTestBlueprint() *blueprint.Blueprint {
	return &blueprint.Blueprint{
		Name: "mut-test",
		Agents: []blueprint.Agent{
			{ID: "@a", Activation: "always", ToolContext: "full"},
			{ID: "@b", Activation: "mention", ToolContext: "full"},
		},
	}
}

func TestNewFloorAppliesLLMAgents(t *testing.T) {
	f := NewFloor(mutationTestBlueprint())

	if got := len(f.agents); got != 2 {
		t.Fatalf("expected 2 agents on floor, got %d", got)
	}
	sess := f.DefaultSession()
	if got := len(sess.AgentContexts); got != 2 {
		t.Errorf("expected 2 AgentContexts in default session, got %d", got)
	}
}

func TestAddAgentDuplicateRejected(t *testing.T) {
	f := NewFloor(mutationTestBlueprint())

	err := f.AddAgent(blueprint.Agent{ID: "@a"}, func(string) {})
	if err == nil {
		t.Fatal("expected error adding duplicate agent, got nil")
	}
	if !strings.Contains(err.Error(), "already exists") {
		t.Errorf("expected 'already exists' error, got: %v", err)
	}
}

func TestAddAgentPropagatesToAllSessions(t *testing.T) {
	f := NewFloor(&blueprint.Blueprint{Name: "empty"}) // no agents in blueprint
	// Create a second session BEFORE adding the agent.
	s2 := NewSession("alt", f)
	f.Sessions["alt"] = s2

	if err := f.AddAgent(blueprint.Agent{ID: "@x", Activation: "always"}, func(string) {}); err != nil {
		t.Fatalf("AddAgent failed: %v", err)
	}

	if f.DefaultSession().GetAgentContext("@x") == nil {
		t.Error("default session missing AgentContext for @x")
	}
	if s2.GetAgentContext("@x") == nil {
		t.Error("alt session missing AgentContext for @x")
	}
}

func TestRemoveAgentPropagatesToAllSessions(t *testing.T) {
	f := NewFloor(mutationTestBlueprint())
	s2 := NewSession("alt", f)
	f.Sessions["alt"] = s2

	if err := f.RemoveAgent("@a"); err != nil {
		t.Fatalf("RemoveAgent failed: %v", err)
	}

	if f.DefaultSession().GetAgentContext("@a") != nil {
		t.Error("default session still has AgentContext for @a")
	}
	if s2.GetAgentContext("@a") != nil {
		t.Error("alt session still has AgentContext for @a")
	}
	// Floor.Agents should no longer contain @a
	for _, a := range f.agents {
		if a.ID == "@a" {
			t.Error("Floor.Agents still contains @a after RemoveAgent")
		}
	}
}

func TestRemoveAgentNotFound(t *testing.T) {
	f := NewFloor(mutationTestBlueprint())
	err := f.RemoveAgent("@nonexistent")
	if err == nil {
		t.Fatal("expected error removing nonexistent agent, got nil")
	}
}

func TestUpdateAgentMutatesInPlace(t *testing.T) {
	f := NewFloor(mutationTestBlueprint())

	if err := f.UpdateAgent("@a", func(a *blueprint.Agent) {
		a.Prompt = "new prompt"
		t := 0.9
		a.Temperature = &t
	}); err != nil {
		t.Fatalf("UpdateAgent failed: %v", err)
	}

	var found *blueprint.Agent
	for i := range f.agents {
		if f.agents[i].ID == "@a" {
			found = &f.agents[i]
			break
		}
	}
	if found == nil {
		t.Fatal("agent @a not found after update")
	}
	if found.Prompt != "new prompt" {
		t.Errorf("expected prompt 'new prompt', got %q", found.Prompt)
	}
	if found.Temperature == nil || *found.Temperature != 0.9 {
		t.Errorf("expected temperature 0.9, got %v", found.Temperature)
	}
}

func TestUpdateAgentNotFound(t *testing.T) {
	f := NewFloor(mutationTestBlueprint())
	err := f.UpdateAgent("@nonexistent", func(a *blueprint.Agent) {})
	if err == nil {
		t.Fatal("expected error updating nonexistent agent, got nil")
	}
}

func TestAddAgentACPRequiresStart(t *testing.T) {
	f := NewFloor(&blueprint.Blueprint{Name: "test"})
	err := f.AddAgent(blueprint.Agent{ID: "@acp", Type: "acp", Command: "echo"}, func(string) {})
	if err == nil {
		t.Fatal("expected error adding ACP agent before Start(), got nil")
	}
	if !strings.Contains(err.Error(), "Start()") {
		t.Errorf("expected error mentioning Start(), got: %v", err)
	}
}

func TestSetBlueprintMeta(t *testing.T) {
	f := NewFloor(mutationTestBlueprint())
	id := f.ID()
	f.SetBlueprintMeta("renamed", "new description")
	if f.ID() != id {
		t.Errorf("renaming the blueprint changed the floor ID to %q", f.ID())
	}
	if f.Blueprint.Name != "renamed" {
		t.Errorf("expected name 'renamed', got %q", f.Blueprint.Name)
	}
	if f.Blueprint.Description != "new description" {
		t.Errorf("expected description 'new description', got %q", f.Blueprint.Description)
	}
}

func TestAddAgentContextPropagationToChat(t *testing.T) {
	// After AddAgent, posting to the session's chat should populate
	// the new agent's context.
	f := NewFloor(&blueprint.Blueprint{Name: "test"})
	sess := f.DefaultSession()
	go func() {
		for range sess.MainRoom.Events() {
		}
	}()

	if err := f.AddAgent(blueprint.Agent{ID: "@new", Activation: "always"}, func(string) {}); err != nil {
		t.Fatalf("AddAgent failed: %v", err)
	}
	sess.MainRoom.Post(ChatMessage{From: "@user", Content: "hello"})

	ctx := sess.GetAgentContext("@new")
	if ctx == nil {
		t.Fatal("@new missing AgentContext")
	}
	if ctx.Len() != 1 {
		t.Errorf("expected 1 entry in @new's context, got %d", ctx.Len())
	}
}

func TestRemoveAgentStopsContextUpdates(t *testing.T) {
	// After RemoveAgent, posting to the session's chat should NOT
	// reach the removed agent's (former) context.
	f := NewFloor(mutationTestBlueprint())
	sess := f.DefaultSession()
	go func() {
		for range sess.MainRoom.Events() {
		}
	}()

	// Grab a reference to @a's context before removing
	ctxA := sess.GetAgentContext("@a")
	if ctxA == nil {
		t.Fatal("@a context missing before remove")
	}

	if err := f.RemoveAgent("@a"); err != nil {
		t.Fatalf("RemoveAgent failed: %v", err)
	}

	sess.MainRoom.Post(ChatMessage{From: "@user", Content: "after remove"})

	// @a's old context shouldn't see the new message.
	for _, e := range ctxA.Entries() {
		if e.Content == "after remove" {
			t.Error("@a's old context received a message after RemoveAgent")
		}
	}
}

// closingFurniture records whether it was closed.
type closingFurniture struct{ closed bool }

func (c *closingFurniture) Name() string            { return "c" }
func (c *closingFurniture) Tools() []furniture.Tool { return nil }
func (c *closingFurniture) Call(string, map[string]interface{}) (interface{}, error) {
	return nil, nil
}
func (c *closingFurniture) Close() error { c.closed = true; return nil }

func TestStopClosesFurniture(t *testing.T) {
	f := NewFloor(mutationTestBlueprint())
	inner := &closingFurniture{}
	f.Furniture["c"] = &observableFurniture{inner: inner, notify: func(Event) {}}
	f.Stop()
	if !inner.closed {
		t.Error("Stop left the furniture open")
	}
}
