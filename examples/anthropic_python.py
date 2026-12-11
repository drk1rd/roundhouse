"""Call Roundhouse with the Anthropic Python SDK (pip install anthropic).

Model names resolve through Roundhouse aliases, so this request can be
served by Anthropic, Bedrock or an OpenAI-compatible provider.
"""
import os

import anthropic

client = anthropic.Anthropic(
    base_url=os.environ.get("ROUNDHOUSE_URL", "http://localhost:8080"),
    api_key=os.environ["ROUNDHOUSE_KEY"],
)

message = client.messages.create(
    model="claude-sonnet-4-5",
    max_tokens=256,
    messages=[{"role": "user", "content": "Name three uses of a turntable in a rail yard."}],
)
print(message.content[0].text)
print(message.usage)
