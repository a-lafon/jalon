package config

import "fmt"

// Context configures the compaction advisor and the offline context report.
type Context struct {
	Enabled bool `yaml:"enabled"`
	// AdviseTokens is the growth of the prompt above the conversation's floor (the
	// size of its first request) at which a context reset is first advised.
	AdviseTokens int `yaml:"advise_tokens"`
	// AdviseStepTokens is how much the prompt must grow after an advice before
	// the next one.
	AdviseStepTokens int `yaml:"advise_step_tokens"`
	// StaleAfterTurns is the age, in user turns, after which a tool result is
	// counted as stale.
	StaleAfterTurns int `yaml:"stale_after_turns"`
	// IdleCompactTokens is the growth above the floor from which the mod compacts
	// a conversation left idle, shortly before its prompt cache expires; 0, the
	// default, never does.
	IdleCompactTokens int `yaml:"idle_compact_tokens"`
	// SubagentAdvice turns on the advice inside a subagent, whose hook jalon
	// init installs only when it is on; false, the default, runs nothing.
	SubagentAdvice bool `yaml:"subagent_advice"`
}

func defaultContext() Context {
	return Context{Enabled: true, AdviseTokens: 200000, AdviseStepTokens: 60000, StaleAfterTurns: 5}
}

func (c Context) validate() error {
	for name, v := range map[string]int{
		"advise_tokens":      c.AdviseTokens,
		"advise_step_tokens": c.AdviseStepTokens,
		"stale_after_turns":  c.StaleAfterTurns,
	} {
		if v <= 0 {
			return fmt.Errorf("context.%s must be positive, got %d", name, v)
		}
	}
	if c.IdleCompactTokens < 0 {
		return fmt.Errorf("context.idle_compact_tokens must be 0 (off) or positive, got %d", c.IdleCompactTokens)
	}
	return nil
}
