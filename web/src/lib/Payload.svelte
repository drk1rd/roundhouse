<script>
  // The stored request and response of one request (payload logging).
  import { api } from './api.js'
  import Icon from './Icon.svelte'

  let { id } = $props()
  let payload = $state(null)
  let missing = $state('') // why nothing is shown
  let view = $state('conversation')

  $effect(() => {
    payload = null
    missing = ''
    api('/admin/api/requests/' + encodeURIComponent(id) + '/payload')
      .then((p) => (payload = p))
      .catch((e) => (missing = e.code === 'payload_logging_off' ? 'off' : e.code === 'payload_not_stored' ? 'none' : e.message))
  })

  function parse(s) {
    try { return JSON.parse(s) } catch { return null }
  }

  // Text of an OpenAI or Anthropic content value.
  function text(c) {
    if (c == null) return ''
    if (typeof c === 'string') return c
    if (Array.isArray(c)) {
      return c.map((p) => {
        if (typeof p === 'string') return p
        if (p.type === 'text' || p.type === 'input_text' || p.type === 'output_text') return p.text
        if (p.type === 'image_url' || p.type === 'image' || p.type === 'input_image') return '[image]'
        if (p.type === 'document' || p.type === 'file' || p.type === 'input_file') return '[file]'
        if (p.type === 'tool_use') return `[tool call ${p.name}] ${JSON.stringify(p.input)}`
        if (p.type === 'tool_result') return `[tool result] ${text(p.content)}`
        if (p.type === 'thinking') return ''
        return `[${p.type}]`
      }).filter(Boolean).join('\n')
    }
    return JSON.stringify(c)
  }

  function requestMessages(body) {
    const b = parse(body)
    if (!b) return null
    const out = []
    if (b.system) out.push({ role: 'system', text: text(b.system) })
    if (b.instructions) out.push({ role: 'system', text: b.instructions })
    for (const m of b.messages || []) {
      let t = text(m.content)
      if (m.tool_calls) t += (t ? '\n' : '') + m.tool_calls.map((c) => `[tool call ${c.function?.name}] ${c.function?.arguments}`).join('\n')
      out.push({ role: m.role, text: t })
    }
    if (b.input !== undefined && !b.messages) {
      if (Array.isArray(b.input) && b.input.every((x) => typeof x === 'object')) {
        for (const m of b.input) out.push({ role: m.role || m.type, text: text(m.content ?? m.output ?? m) })
      } else out.push({ role: 'input', text: Array.isArray(b.input) ? b.input.join('\n') : String(b.input) })
    }
    return out
  }

  // The assistant's answer from a JSON body or an SSE stream.
  function responseText(body) {
    if (!body) return ''
    if (body.startsWith('data:') || body.startsWith('event:')) {
      let s = ''
      for (const line of body.split('\n')) {
        if (!line.startsWith('data:')) continue
        const d = parse(line.slice(5).trim())
        if (!d) continue
        s += d.choices?.[0]?.delta?.content ?? ''
        if (d.type === 'content_block_delta') s += d.delta?.text ?? ''
        if (d.type === 'response.output_text.delta') s += d.delta ?? ''
      }
      return s
    }
    const b = parse(body)
    if (!b) return body
    if (b.error) return `Error: ${b.error.message || JSON.stringify(b.error)}`
    if (b.choices) {
      const m = b.choices[0]?.message || {}
      let s = text(m.content)
      if (m.tool_calls) s += (s ? '\n' : '') + m.tool_calls.map((c) => `[tool call ${c.function?.name}] ${c.function?.arguments}`).join('\n')
      return s
    }
    if (b.content) return text(b.content)
    if (b.output_text) return b.output_text
    if (b.output) return b.output.map((o) => text(o.content)).filter(Boolean).join('\n')
    if (b.data && b.object === 'list') return `${b.data.length} embedding(s)`
    return body
  }

  function pretty(s) {
    const v = parse(s)
    return v ? JSON.stringify(v, null, 2) : s
  }

  const messages = $derived(payload?.request ? requestMessages(payload.request) : null)
  const answer = $derived(payload ? responseText(payload.response) : '')
</script>

<div>
  <div class="head">
    <h3 class="section-title">Request and response</h3>
    {#if payload}
      <div class="segmented">
        <button aria-pressed={view === 'conversation'} onclick={() => (view = 'conversation')}>Conversation</button>
        <button aria-pressed={view === 'raw'} onclick={() => (view = 'raw')}>Raw</button>
      </div>
    {/if}
  </div>

  {#if missing === 'off'}
    <p class="note">Payload logging is off, so prompts and responses are not stored. Set <code>payloads.enabled</code> in the config to store them.</p>
  {:else if missing === 'none'}
    <p class="note">No prompt or response was stored for this request. It may be outside the keys and models that payload logging covers.</p>
  {:else if missing}
    <p class="note">{missing}</p>
  {:else if !payload}
    <p class="note">Loading</p>
  {:else}
    {#if payload.request_truncated || payload.response_truncated}
      <p class="note warn"><Icon name="alert" size={13} />Stored {payload.request_truncated && payload.response_truncated ? 'request and response were' : payload.request_truncated ? 'request was' : 'response was'} cut at the size limit.</p>
    {/if}
    {#if view === 'conversation'}
      {#if payload.request == null}
        <p class="note">The request text was not stored (it was blocked by a guardrail).</p>
      {:else if messages}
        {#each messages as m}
          <div class="msg"><div class="role">{m.role}</div><div class="text">{m.text}</div></div>
        {/each}
      {:else}
        <pre>{payload.request}</pre>
      {/if}
      <div class="msg answer"><div class="role">response</div><div class="text">{answer || '(empty)'}</div></div>
    {:else}
      <div class="label">Request</div>
      <pre>{payload.request == null ? '(not stored)' : pretty(payload.request)}</pre>
      <div class="label">Response</div>
      <pre>{payload.response == null ? '(none)' : pretty(payload.response)}</pre>
    {/if}
  {/if}
</div>

<style>
  .head { display: flex; align-items: center; justify-content: space-between; gap: 10px; margin-bottom: 10px; }
  .head .section-title { margin: 0; }
  .note { margin: 0; font-size: 12.5px; color: var(--text-tertiary); display: flex; gap: 6px; align-items: center; }
  .note.warn { color: var(--warn-text, #d29922); margin-bottom: 10px; }
  .note code { font-family: var(--mono); font-size: 12px; color: var(--text-secondary); }
  .msg { border: 1px solid var(--border); border-radius: var(--radius, 3px); margin-bottom: 8px; background: var(--surface-2); }
  .msg.answer { border-color: var(--border-strong); background: var(--surface-3); }
  .role { font-family: var(--mono); font-size: 11px; text-transform: uppercase; letter-spacing: 0.04em; color: var(--text-tertiary); padding: 6px 10px 0; }
  .text { padding: 4px 10px 8px; font-size: 13px; line-height: 1.5; white-space: pre-wrap; overflow-wrap: anywhere; max-height: 320px; overflow: auto; }
  .label { font-size: 12px; color: var(--text-tertiary); margin: 4px 0 6px; }
  pre { margin: 0 0 12px; padding: 10px; font-family: var(--mono); font-size: 12px; line-height: 1.5; background: var(--page); border: 1px solid var(--border); border-radius: var(--radius, 3px); white-space: pre-wrap; overflow-wrap: anywhere; max-height: 420px; overflow: auto; color: var(--text-primary); }
</style>
