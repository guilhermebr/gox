# Benchmarks

What gox costs per request, per server-sent event and per rate limiter
call, measured so a change can be compared with what came before it. There is no pass or fail
threshold and CI does not run them: timings from a shared runner are noise.

```bash
make bench                                  # everything, 10 samples each, about 15 minutes
make bench BENCH=HTTPResponse               # a regular expression, as in go test -bench
make bench BENCH=Publish COUNT=6 BENCHTIME=500ms
```

## Compare two versions

Run both on the same idle machine, one after the other, and let
[`benchstat`](https://pkg.go.dev/golang.org/x/perf/cmd/benchstat) say
whether they differ. The numbers below come from another machine, so do not
compare a run of yours with them.

```bash
go install golang.org/x/perf/cmd/benchstat@latest
make -s bench > new.out                     # on the change
git switch --detach main
make -s bench > old.out
benchstat old.out new.out
```

`B/op` and `allocs/op` barely vary between runs; `ns/op` does, so trust a
time only with the interval benchstat prints next to it.

## What each one measures

The HTTP benchmarks are in `http_bench_test.go`, the SSE ones in
`pkg/sse/sse_bench_test.go` and the rate limiter ones in
`pkg/ratelimit/ratelimit_bench_test.go`. Requests and streams are served in process to a
writer that discards them: connections, the kernel and TLS are left out.

| Benchmark | Load |
|---|---|
| `HTTPChain` | An empty 200 and a 43-byte JSON body, on a plain `ServeMux` (`chain=off`) and behind the default chain (`chain=on`). |
| `HTTPResponse` | Bodies of 1 KiB, 100 KiB and 1 MiB with the request timeout on, which buffers them; written in one call or in 32 KiB pieces, as `io.Copy` does. |
| `HTTPBufferedMemory` | Live heap per response while 100 responses are written and not yet sent. |
| `HTTPUnmatched` | A 404 for an unknown path and a 405 for a known path with the wrong method, against eight routes: on a plain `ServeMux` (`mux`), which answers in plain text, behind `httpserver.Handler` (`envelope`), which renders the error envelope, and behind the default chain (`chain=on`). |
| `Publish` | One `Publish` with 100, 1,000 and 10,000 subscribers; one exact topic, one template or 32 exact topics each; 1%, 10% or 100% of them interested. Queueing only. |
| `Deliver` | From `Publish` until every one of 100, 1,000 or 10,000 open streams has written the event. |
| `Replay` | One reconnect against a full history of 1,000 updates, by how many it missed and what share of them it subscribes to. `missed=unknown` is an ID no longer in the history. |
| `Reconnect` | 100 or 1,000 clients reconnecting at once against a full history. `lock-wait-ns/op` adds up the time all of them waited for the hub's lock. |
| `Allow` | One goroutine calling `ratelimit.Limiter.Allow` on one key, and going round 100,000 keys that stay in memory. Never refused. |
| `AllowParallel` | The same from `GOMAXPROCS` goroutines at once: what the limiter's single lock costs. |
| `AllowLimited` | A key that is refused on every call. |
| `AllowNewKeys` | A key never seen before on every call, with buckets that fill in 10ms: creating a bucket plus dropping the ones that went idle. `live-keys` is how many are in memory at the end. |
| `AllowIdleKeys` | One busy key while a million keys that went idle together are dropped, two per call. |

The chain writes its JSON access log to `io.Discard` and collects metrics;
traces are not exported. `HTTPChain`, `HTTPResponse` and `HTTPUnmatched` run `GOMAXPROCS`
requests at a time, so their `ns/op` is elapsed time divided by requests,
not the latency of one. With `chain=off` nothing copies the body, so read
those rows as the harness's own cost.

## Baseline

Root v0.8.0, go1.27.5 linux/amd64, `GOMAXPROCS=4`, a virtual machine with 4
Intel Xeon vCPUs at 2.10 GHz and 15 GiB of memory, 2026-12-26. Medians of 10
samples of 1s.

| HTTP | ns/op | B/op | allocs/op |
|---|---:|---:|---:|
| empty, `chain=off` | 206 | 0 | 0 |
| empty, `chain=on` | 7,579 | 6.5 KiB | 79 |
| JSON, `chain=off` | 271 | 64 B | 2 |
| JSON, `chain=on` | 7,980 | 6.7 KiB | 82 |
| 1 KiB, `chain=on` | 8,668 | 7.6 KiB | 80 |
| 100 KiB in one write, `chain=on` | 60,030 | 110.7 KiB | 80 |
| 100 KiB in 32 KiB pieces, `chain=on` | 119,300 | 222.9 KiB | 83 |
| 1 MiB in one write, `chain=on` | 447,500 | 1.0 MiB | 83 |
| 1 MiB in 32 KiB pieces, `chain=on` | 1,822,000 | 5.2 MiB | 99 |

Live heap per buffered response, 100 in flight, `chain=on`: 5.3 KiB for a
1 KiB body, 108 KiB for 100 KiB, 1.0 MiB for 1 MiB.

| `Publish`, time per update | 1% interested | 10% | 100% |
|---|---:|---:|---:|
| 100 subscribers, exact | 3.2 µs | 3.2 µs | 5.8 µs |
| 100, template | 2.8 µs | 3.3 µs | 5.9 µs |
| 100, 32 exact | 42 µs | 42 µs | 49 µs |
| 1,000, exact | 23 µs | 28 µs | 155 µs |
| 1,000, template | 25 µs | 30 µs | 248 µs |
| 1,000, 32 exact | 460 µs | 482 µs | 727 µs |
| 10,000, exact | 248 µs | 527 µs | 2.1 ms |
| 10,000, template | 360 µs | 663 µs | 3.2 ms |
| 10,000, 32 exact | 11.9 ms | 12.2 ms | 15.7 ms |

| `Deliver` | time/op | B/op | allocs/op |
|---|---:|---:|---:|
| 100 streams | 236 µs | 65.9 KiB | 805 |
| 1,000 streams | 2.0 ms | 656.8 KiB | 8,006 |
| 10,000 streams | 22.4 ms | 6.4 MiB | 80,010 |

| `Replay` | time/op | B/op | allocs/op |
|---|---:|---:|---:|
| missed 0 | 3.3 µs | 0 | 0 |
| missed 100, all of interest | 45.7 µs | 40.7 KiB | 208 |
| missed 100, 1% of interest | 18.0 µs | 9.5 KiB | 201 |
| missed 999, all of interest | 333 µs | 324.9 KiB | 2,009 |
| missed 999, 1% of interest | 174 µs | 96.9 KiB | 2,003 |
| unknown ID | 3.4 µs | 96 B | 1 |

| `Reconnect`, the whole wave | time/op | lock wait, all clients | B/op |
|---|---:|---:|---:|
| 100 clients, missed 10 | 3.2 ms | 0.12 s | 2.4 MiB |
| 100 clients, missed 999 | 74 ms | 5.2 s | 97.1 MiB |
| 1,000 clients, missed 10 | 35 ms | 14.3 s | 23.9 MiB |
| 1,000 clients, missed 999 | 710 ms | 522 s | 971 MiB |

`B/op` counts what was allocated during the operation, including by the
harness, not what was live at once.

### Rate limiter

`pkg/ratelimit` at its first version, go1.27.5 linux/amd64, `GOMAXPROCS=4`,
the same kind of machine, 2026-12-28. Medians of 10 samples of 1s. The
limiter reads the wall clock, which is a good part of the first row.

| `ratelimit` | ns/op | B/op | allocs/op |
|---|---:|---:|---:|
| `Allow`, 1 key | 110 | 0 | 0 |
| `Allow`, 100,000 keys | 272 | 0 | 0 |
| `AllowParallel`, 1 key | 217 | 0 | 0 |
| `AllowParallel`, 100,000 keys | 444 | 6 | 0 |
| `AllowLimited` | 120 | 0 | 0 |
| `AllowNewKeys` | 492 | 73 | 2 |
| `AllowIdleKeys`, 1,000,000 idle | 883 | 0 | 0 |

`AllowNewKeys` ended with about 20,000 keys in memory: the ones created in
the last 10ms.
