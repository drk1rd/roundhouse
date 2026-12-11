// Call Roundhouse with the OpenAI Node SDK (npm install openai).
import OpenAI from "openai";

const client = new OpenAI({
  baseURL: (process.env.ROUNDHOUSE_URL ?? "http://localhost:8080") + "/v1",
  apiKey: process.env.ROUNDHOUSE_KEY,
  defaultHeaders: { "X-Gateway-Tags": "feature=examples,env=dev" },
});

const { data, response } = await client.chat.completions
  .create({ model: "smart", messages: [{ role: "user", content: "Say hello." }] })
  .withResponse();

console.log(data.choices[0].message.content);
console.log("served by", response.headers.get("x-gateway-provider"), "request", response.headers.get("x-request-id"));
