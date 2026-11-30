/**
 * The conversation as markdown. With toolCalls, an agent's tool calls come
 * before its text, each in a code block: the call, then its output.
 */
export function transcript(messages, { toolCalls = false } = {}) {
  return messages
    .filter((m) => !m.isPass)
    .map((m) => {
      const calls = toolCalls ? (m.toolInteractions || []).map(toolCallBlock) : []
      if (calls.length === 0) return `**[${m.from}]:** ${m.content}`
      return [`**[${m.from}]:**`, ...calls, m.content].filter(Boolean).join('\n\n')
    })
    .join('\n\n')
}

function toolCallBlock(call) {
  const head = ['▶', call.Command, call.Arguments].filter(Boolean).join(' ')
  const text = [head, (call.Output || '').trimEnd()].filter(Boolean).join('\n')
  // A fence longer than any run of backticks inside.
  const runs = (text.match(/`+/g) || []).map((run) => run.length)
  const fence = '`'.repeat(Math.max(3, ...runs.map((n) => n + 1)))
  return `${fence}\n${text}\n${fence}`
}
