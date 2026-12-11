#!/bin/sh
# Raw HTTP calls to Roundhouse. Needs ROUNDHOUSE_KEY; the admin calls need ROUNDHOUSE_ADMIN_TOKEN.
set -eu
URL=${ROUNDHOUSE_URL:-http://localhost:8080}

# Chat completion; -i shows the X-Gateway-* response headers.
curl -si "$URL/v1/chat/completions" \
  -H "Authorization: Bearer $ROUNDHOUSE_KEY" \
  -H "X-Gateway-Tags: feature=examples" \
  -d '{"model":"smart","messages":[{"role":"user","content":"Hello"}]}'
echo

# Pin to one target, or turn fallback off (the key needs allow_overrides).
# curl -s "$URL/v1/chat/completions" -H "Authorization: Bearer $ROUNDHOUSE_KEY" \
#   -H "X-Gateway-Route: openrouter/anthropic/claude-sonnet-4.5" \
#   -d '{"model":"smart","messages":[{"role":"user","content":"Hello"}]}'

# Models this key may use.
curl -s "$URL/v1/models" -H "Authorization: Bearer $ROUNDHOUSE_KEY"
echo

if [ -n "${ROUNDHOUSE_ADMIN_TOKEN:-}" ]; then
  # Spend per application and provider over the last 7 days.
  curl -s "$URL/admin/api/usage?group_by=key,provider" -H "Authorization: Bearer $ROUNDHOUSE_ADMIN_TOKEN"
  echo
  # The last 5 requests that needed a fallback.
  curl -s "$URL/admin/api/requests?fallback=true&limit=5" -H "Authorization: Bearer $ROUNDHOUSE_ADMIN_TOKEN"
  echo
fi
