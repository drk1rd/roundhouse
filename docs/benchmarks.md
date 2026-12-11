# Benchmarks

The question that matters for a gateway is how much latency it adds to each
call. Model calls take hundreds of milliseconds to minutes, so a gateway
should add well under a millisecond.

## Method

`test/bench` starts an upstream that answers instantly with a fixed
completion, and a Roundhouse instance in the same process that routes the
model `bench` to it. It sends the same load straight to the upstream, then
through Roundhouse, and reports the difference.

- 32 concurrent clients, keep-alive connections, 10 seconds per run after a
  one-second warm-up
- The full request path: key check, limits, routing, failover bookkeeping
  and a usage record (request logging off)
- One machine for everything, so the numbers include contention between the
  load generator, the gateway and the upstream

```bash
go run ./test/bench -c 32 -d 10s
go run ./test/bench -c 32 -d 10s -stream
```

## Results

Apple M5 Pro (15 cores), macOS, Go 1.27.5.

Non-streaming chat completions:

| | Requests/s | p50 | p90 | p99 | Errors |
|---|---:|---:|---:|---:|---:|
| Direct to upstream | 117,407 | 241 µs | 401 µs | 893 µs | 0 |
| Through Roundhouse | 59,765 | 498 µs | 715 µs | 1.35 ms | 0 |
| **Added by Roundhouse** | | **256 µs** | **314 µs** | **454 µs** | |

Streaming chat completions (seven SSE events per response, with usage
collected from the stream):

| | Requests/s | p50 | p90 | p99 | Errors |
|---|---:|---:|---:|---:|---:|
| Direct to upstream | 117,809 | 239 µs | 399 µs | 896 µs | 0 |
| Through Roundhouse | 33,023 | 914 µs | 1.27 ms | 1.94 ms | 0 |
| **Added by Roundhouse** | | **674 µs** | **874 µs** | **1.05 ms** | |

## Reading the numbers

- Roundhouse adds about a quarter of a millisecond to a normal request and
  about two thirds of a millisecond to a stream. That holds at tens of
  thousands of requests per second on one machine.
- Streams cost more because each event is parsed to find usage and to apply
  the idle timeout. Each event is also flushed to the client as it arrives.
- The requests-per-second figures are limited by the load generator and the
  upstream sharing the same CPUs. In production the limit is almost always
  the providers' own rate limits.
- With Postgres enabled, usage is written in batches off the request path,
  so these numbers do not change.

Run the benchmark on your own hardware before sizing a deployment.
