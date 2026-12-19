# iOS feasibility result

Measured on a GitHub Actions macOS runner (`macos-15`) in the iOS simulator, on 2026-12-17 (UTC). The Go engine was unchanged; it ran inside the simulator app with an in-memory TUN device and sent UDP packets through an SSH tunnel to a local sship server and a local echo server.

The numbers come from the `selfcheck.json` of workflow run [49973015733](https://github.com/wencaiwulue/sship/actions/runs/49973015733) ("iOS", job "Simulator self-check"), for commit `56dca8a` of the branch `docs/ios-feasibility-plan`.

## Result

| Measurement | Value |
|---|---|
| Go library compiled for iOS devices and the simulator | yes (CI job "Simulator self-check") |
| App compiled for the simulator | yes (same job) |
| Packets sent / received | 2000 / 2000 |
| Payload per packet | 1200 bytes |
| Data through the tunnel | 2400000 bytes (2.3 MB) in 3103 ms |
| Throughput | 6.19 Mbit/s |
| Go memory after the self-check (Sys / HeapAlloc) | 25534489 / 1045048 bytes |
| Process memory before the self-check (phys_footprint) | 32332352 bytes (30.8 MB) |
| Process memory after the self-check (phys_footprint) | 42424896 bytes (40.5 MB) |
| Goroutines after the self-check | 2 |

The process memory is read by the app: once right before the self-check starts the engine, and once after the self-check has stopped the engine and the Go runtime has run its garbage collection.

## Verdict

35 MB to 50 MB: at risk; memory use must come down before a device test.

Running in the simulator does not mean sship works on iOS yet.

## What is verified and how

- The Go library and the app compile for iOS: the job "Simulator self-check" built both on a macOS runner.
- The engine runs in an iOS process and passes traffic: every packet of the self-check came back through the tunnel, in the first run and in a second run of the same commit ([run 49973015733](https://github.com/wencaiwulue/sship/actions/runs/49973015733)).
- The memory and throughput numbers above come from that run's `selfcheck.json`.

## What is still missing for a device test

- Xcode on this Mac, a paid Apple Developer Program account and an iPhone.
- A real tunnel: this phase moved packets through an in-memory device, not Apple's tunnel interface.
- An SSH connection that goes through Apple's networking interface, so the tunnel does not carry its own connection.
- Memory and throughput measured on the iPhone; the numbers here are from the simulator.

## Limits of this measurement

- The simulator runs on a Mac, not on an iPhone. The memory of a real device is not measured.
- No real tunnel was used: packets crossed an in-memory device, not Apple's tunnel interface.
- The SSH connection went directly to a local test server. It did not cross a real network.
- The self-check sent and waited for one packet at a time, so the throughput is a round-trip rate and not the maximum of the tunnel.
- The process memory before the self-check is already large: 32332352 bytes (30.8 MB), read after the Go library had been linked into the app and the app had started, but before the engine started. The self-check raised it by 10092544 bytes (9.6 MB). Most of the after value was there before any packet was sent.
- One run is not a stable measurement. The workflow was run a second time on the same commit (attempt 2 of [run 49973015733](https://github.com/wencaiwulue/sship/actions/runs/49973015733)) and also passed, with 2000 of 2000 packets. That run measured 32070208 bytes (30.6 MB) before and 46078528 bytes (43.9 MB) after the self-check, and a throughput of 9.10 Mbit/s (2400000 bytes in 2110 ms). The after value differs by 3653632 bytes (3.5 MB) between the two runs. Both are in the 35 MB to 50 MB band, so the verdict does not change.

## What could bring the memory down

These are directions for a later phase. None of them has been tried or measured.

- **Give the Go runtime a memory limit.** After the self-check the runtime held 25534489 bytes of system memory while the live heap was 1045048 bytes, and nothing in this repository sets a memory limit or asks the runtime to return memory. A later phase could set a soft limit from the mobile package and ask the runtime to release memory once a session is idle, then measure whether the process memory follows.
- **Keep the app updater out of the iOS framework.** The bound package `pkg/mobile` contains the Android app updater (`pkg/mobile/update.go`), which uses the release downloading and installing code of `pkg/update` (`pkg/update/metadata.go`, `pkg/update/install.go`: `net/http`, `archive/zip`, `os/exec`). A tunnel does not need any of it, and the framework binds the whole package (`Makefile`, target `ios-framework`), so that code is linked into the iOS app today. A later phase could move the updater into a package that only the Android app binds, or separate it with build tags, then measure the process memory before the self-check again.
- **Reuse packet buffers.** In `pkg/netstack`, every datagram and every forwarded flow gets a freshly allocated buffer (`datagram.go`, `forwarder.go`, `handler.go`). A later phase could take these buffers from a pool so that a run of packets does not grow the heap, and compare the heap after a self-check with the 1045048 bytes measured here.
