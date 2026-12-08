# Testing OFC Floors

> How to test blueprints, evaluate agent behavior, and build automated test suites

OFC provides three levels of testing, from quick command-line checks to full Go integration tests.

## 1. JSONL output (`ofc run --json`)

The `--json` flag outputs all floor events as JSONL (one JSON object per line) to stdout. This is the foundation — pipe it into `jq`, scripts, or `ofc eval`.

```bash
ofc run -f blueprint.yaml "add a task for testing" --json > run.jsonl
```

Each line is a self-contained event (shown without its `time`):

```jsonl
{"type":"floor_started","name":"my-floor","agents":["@planner","@coder"],"furniture":["tasks"]}
{"type":"message_posted","message":{"from":"@user","content":"add a task for testing"}}
{"type":"agent_label","agent_id":"@planner"}
{"type":"thought","agent_id":"@planner","token":"The user wants a task "}
{"type":"token","agent_id":"@planner","token":"Let me "}
{"type":"tool_call_started","agent_id":"@planner","id":"tc1","title":"tasks.add_task","arguments":{"title":"testing"}}
{"type":"tool_call_result","agent_id":"@planner","id":"tc1","title":"tasks.add_task","arguments":{"title":"testing"},"output":"{...}","duration_ms":0.412}
{"type":"agent_finished","agent_id":"@planner","duration_ms":1840.2,"usage":{"input_tokens":820,"output_tokens":45,"total_tokens":865,"cached_tokens":null,"reasoning_tokens":null}}
{"type":"message_posted","message":{"from":"@planner","content":"I've added the task."}}
{"type":"floor_stopped"}
```

`thought` events carry model reasoning (`<think>` blocks or `reasoning_content`).
They are separate from `token` because reasoning is displayed but never fed back
as context — see [thinking](BLUEPRINT.md#thinking) for the modes.

Tool calls have `arguments`, a JSON value: normally an object, a string holding
the raw text if a model's arguments aren't valid JSON, or `null` if they are not
known. An ACP agent may send the arguments after the call started, so read them
from `tool_call_result`. The output of a failed call starts with `[ERROR: `.
`duration_ms` is `null` if the agent reported the call only once it had ended.

### Timings and token usage

Every event has a `time`, when it happened: UTC in RFC 3339 with microseconds,
so times sort as text. Durations are in milliseconds.

| Event | Has | Covers |
|---|---|---|
| `model_call` | `model`, `duration_ms`, `first_token_ms`, `first_content_ms`, `attempts`, `retry_ms`, `finish_reason`, `usage` | one request of an LLM agent to its model; `first_token_ms` is the time to the first reasoning, content or tool call, `first_content_ms` to the first content or tool call |
| `tool_call_result` | `duration_ms` | one tool call |
| `agent_finished` | `duration_ms`, `usage` | an agent's whole turn, also if it passes or fails |
| `address_decided` | `duration_ms`, and `model`, `attempts`, `retry_ms`, `usage` if a model decided | one floor control decision with its retries |

A rate-limited request (HTTP 429) is sent again, up to 5 times in all. The wait
is the server's `extra_fields.retry_after_ms` (bifrost) or `Retry-After` header,
else 2, 4, 8, 16 seconds, plus up to 20% at random. A server asking for more than
60 seconds gets no retry. A `model_retry` event precedes each wait of an agent.
In `model_call`, `attempts` is how often the request was sent, `retry_ms` the time
before the last attempt, and the other fields are of the last attempt: rejected
ones don't make `usage` unknown. `duration_ms` of `agent_finished` and
`address_decided` includes the waits.

`usage` has `input_tokens`, `output_tokens`, `total_tokens`, `cached_tokens` and
`reasoning_tokens`. **`null` means unknown; 0 means the provider reported 0.**
`usage` itself is `null` if nothing was reported. Sums are unknown where one of
their parts is: a turn with one model call without `cached_tokens` has
`"cached_tokens": null`.

Counts are passed on as reported. Providers and agents differ in whether input
tokens include cached ones, and an ACP agent may report only part of its turn.
Requests to models always ask for usage (`stream_options.include_usage`).

The times of `model_call` count from when ofc sends the request, and end when
the reply's chunks arrive at ofc, so they include the network and any proxy on
the way. A provider or gateway that holds back part of the reply and sends it at
once (Anthropic models through bifrost send their reasoning right before the
answer) moves them.

A model that streams its reasoning has `first_token_ms` < `first_content_ms`;
the difference is how long it reasoned. A model that doesn't stream it, or
reasons unseen (as Gemini may, even with `reasoning_effort: none`), has both the
same, with the reasoning before them. Either way, the rate at which the visible
output was written is `(output_tokens - reasoning_tokens) / (duration_ms -
first_content_ms)`. `first_content_ms` is `null` if no content or tool call
arrived, for example when a call was cut off while reasoning.

`jq`'s `add` counts `null` as 0, so check for it when summing:

```bash
# All tokens of the run, null if any are unknown. A turn's usage includes its model calls.
jq -s '[.[] | select(.type == "agent_finished" or .model != null and .type == "address_decided")
  | .usage.total_tokens] | if any(. == null) then null else add end' run.jsonl

# Where did the time go?
jq -c 'select(.duration_ms != null) | [.type, .agent_id, .title, .duration_ms]' run.jsonl
```

### Quick checks with jq

```bash
# Was a specific tool called?
jq -e 'select(.type == "tool_call_started" and (.title | contains("tasks")))' run.jsonl

# Which calls were made, with which arguments?
jq -c 'select(.type == "tool_call_result") | [.title, .arguments]' run.jsonl

# Did a specific agent speak?
jq -e 'select(.type == "message_posted" and .message.from == "@planner")' run.jsonl

# Any errors?
jq -e 'select(.type == "agent_error")' run.jsonl

# Extract all agent messages
jq -r 'select(.type == "message_posted") | "\(.message.from): \(.message.content)"' run.jsonl
```

## 2. LLM evaluation (`ofc eval`)

`ofc eval` reads text from stdin, sends it to an LLM with your evaluation prompt, and outputs a structured score.

```bash
echo "The agent analyzed data and found three trends" | \
  ofc eval "Was the analysis thorough and data-driven? Score 1-5"
```

Output:
```json
{"score": 4, "reasoning": "The agent identified multiple trends, suggesting systematic analysis..."}
```

### Piping from `ofc run`

The real power is combining `--json` with `eval`:

```bash
ofc run -f blueprint.yaml "analyze the sales data" --json | \
  ofc eval "Did the agent delegate coding tasks to @code rather than writing code itself?"
```

### How evaluation works

The eval command replaces the agent's system prompt with an evaluation prompt that instructs the LLM to score the input on a 1-5 scale and return structured JSON:

```
You are an evaluator. You will be given text to evaluate and a set of evaluation criteria.

Evaluation criteria:
<your prompt from the command line>

Read the provided text carefully and evaluate it according to the criteria above.
Respond with ONLY a JSON object in this exact format, nothing else:
{"score": <1-5>, "reasoning": "<brief explanation>"}

Where 1 = very poor, 2 = poor, 3 = acceptable, 4 = good, 5 = excellent.
```

The input text (from stdin) is sent as the user message. The LLM's response is parsed as JSON (markdown code fences are stripped if present).

### Configuration

`ofc eval` gets its LLM config from the project's blueprint:

```bash
# Uses first LLM agent's endpoint/model from blueprint.yaml
ofc eval "Score this"

# Use a specific agent's config
ofc eval --agent @eval "Score this"

# Use a specific blueprint
ofc eval -f path/to/blueprint.yaml "Score this"

# Standalone (no blueprint needed)
ofc eval --endpoint http://localhost:11434/v1 --model llama3 "Score this"
```

## 3. Go integration tests (`ofctest`)

The `ofctest` package lets you test floors from Go tests — mechanical assertions on events plus LLM-as-judge evaluation.

```go
package myfloor_test

import (
    "os"
    "testing"

    "github.com/openfloorcontrol/ofc/ofctest"
)

func TestTaskCreation(t *testing.T) {
    if os.Getenv("OFC_INTEGRATION") == "" {
        t.Skip("set OFC_INTEGRATION=1 to run (requires LLM endpoint)")
    }

    result := ofctest.RunFloor(t, "blueprint.yaml",
        "Add a task: write unit tests for the auth module")

    // Mechanical assertions
    result.AssertNoErrors(t)
    result.AssertAgentSpoke(t, "@planner")
    result.AssertToolCalled(t, "tasks.add_task")
    result.AssertContentContains(t, "@planner", "task")

    // LLM-as-judge evaluation
    ev := result.Eval(t, "Did the agent create a new task (not just list existing ones)?")
    ev.AssertMinScore(t, 3)
}
```

### Available assertions

| Method | Description |
|--------|-------------|
| `AssertAgentSpoke(t, agentID)` | Agent posted at least one message |
| `AssertToolCalled(t, toolSubstr)` | A tool call title contains the substring |
| `AssertNoErrors(t)` | No agent error events |
| `AssertContentContains(t, agentID, substr)` | Agent message contains substring |
| `Eval(t, prompt)` | Run LLM evaluation, returns `*EvalResult` |
| `EvalResult.AssertMinScore(t, min)` | Evaluation score >= minimum (1-5 scale) |

### Running tests

```bash
# Regular tests (integration tests skip automatically)
go test ./...

# With integration tests (requires running LLM endpoint)
OFC_INTEGRATION=1 go test ./... -timeout 120s
```

### How it works

`RunFloor` loads the blueprint, starts the full floor (including furniture), runs all agents through the controller, and collects events — same as `ofc run --json` but in-process. The `Eval` method uses the first LLM agent's config to run the evaluation.

## 4. Live ACP checks (`tests/live/opencode`)

`go test` covers ACP with `cli/acp/fakeagent`, a deterministic agent. The same agent makes a floor without a model for checks by hand — the CLI, `--web`, `ofc building`:

```bash
make fakeagent                                        # builds cli/fakeagent (gitignored)
ofc run -f examples/fake/blueprint.yaml 'hi mcp=tasks.add_task{"title":"x"}'
```

`@fake` answers with its pid, its session's prompt count and the prompt; `mcp=<furniture>.<tool>{json}` in a message makes it call that tool, `sleep=<ms>` delays its answer (see the comment in `cli/acp/fakeagent/main.go`).

To check the same behavior against a real agent and model, run:

```bash
mfc set <name> tags ofc-test             # once: tag a cheap model for live tests
tests/live/opencode/run.sh [mf-model]    # default: @ofc-test; OFC=path/to/ofc to pick a binary
```

It runs opencode through `mfc run opencode <model> -- acp` and checks a one-shot turn, that two web sessions get separate opencode processes and conversations, and that `ofc run --session` resumes the agent's session in a new process. Work files stay in a temp dir printed at the start.

## 5. Floor control cases (`ofc floor-control eval`)

A blueprint's [floor control](BLUEPRINT.md#floor-control) model decides, after each message, whom it addresses. Its prompt — the general part, the agents' `turn_prompt`s — is tuned against a file of cases, each a short conversation and the answer you expect:

```yaml
cases:
  - name: customer asks Maya by name without a question mark
    history:                    # oldest first, "@speaker: text"
      - "@hiro: The D750 came out in 2014."
      - "@user: What do you think about the D750, Maya"
    want: call @maya            # or a list of acceptable answers
  - name: Maya answers Hiro's question, back to Hiro
    history:
      - "@hiro: @maya? is the sensor still competitive?"
      - "@maya: Yes, still very good."
    stack: ["@user -> @hiro", "@hiro -> @maya"]   # optional, outermost first
    passed: ["@danny"]                            # optional
    want: nobody
```

```bash
ofc floor-control eval cases.yaml -f blueprint.yaml               # the blueprint's floor_control.model
ofc floor-control eval cases.yaml --model gemini-3.8-flash --runs 3
```

A run hits when the model's answer gives the floor to the same participant as one of the wanted answers would, under the floor's rules: after Hiro answered the user's question, `nobody` and `call @user` both give the user the floor, and with `default_agent: "@hiro"` a user's `nobody` and `chime @hiro` both give it to Hiro. A wanted answer must name `@user` or an agent of the blueprint. Each run prints ✓ or ✗ with the model's answer, who gets the floor, and the reason, and at the end the hits, how many answers were invalid, how many needed a retry, and how many calls failed (model unreachable, API errors). It exits non-zero on a miss. The agents, their `turn_prompt`s and `floor_control` come from the blueprint; `--model` takes any model reference, which makes comparing models one loop over `--model`. These are prompt checks, not `go test`: they call a real model.

## Choosing an approach

| Approach | Best for | Requires |
|----------|----------|----------|
| `--json` + `jq` | Quick ad-hoc checks, CI smoke tests | `jq` |
| `ofc eval` | Evaluating output quality, prompt iteration | LLM endpoint |
| `ofctest` | Automated test suites, regression testing | Go, LLM endpoint |
| `ofc floor-control eval` | Tuning who-speaks-next prompts, comparing models | LLM endpoint |

All three approaches compose: `ofctest` uses the same floor machinery as `ofc run --json`, and `Eval()` calls the same code as `ofc eval`.

ofc. 🎤
