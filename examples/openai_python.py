"""Call Roundhouse with the OpenAI Python SDK (pip install openai)."""
import os

from openai import OpenAI

client = OpenAI(
    base_url=os.environ.get("ROUNDHOUSE_URL", "http://localhost:8080") + "/v1",
    api_key=os.environ["ROUNDHOUSE_KEY"],
    # Tags are attached to this request's usage record.
    default_headers={"X-Gateway-Tags": "feature=examples,env=dev"},
)

# A normal request. "smart" is an alias defined in roundhouse.yaml.
raw = client.chat.completions.with_raw_response.create(
    model="smart",
    messages=[{"role": "user", "content": "In one sentence, what is an LLM gateway?"}],
)
resp = raw.parse()
print(resp.choices[0].message.content)
print("served by", raw.headers.get("x-gateway-provider"), raw.headers.get("x-gateway-upstream-model"),
      "after", raw.headers.get("x-gateway-attempts"), "attempt(s)")

# Streaming. Failover still happens until the first token arrives.
stream = client.chat.completions.create(
    model="smart",
    messages=[{"role": "user", "content": "Count from one to five."}],
    stream=True,
)
for chunk in stream:
    if chunk.choices and chunk.choices[0].delta.content:
        print(chunk.choices[0].delta.content, end="", flush=True)
print()
