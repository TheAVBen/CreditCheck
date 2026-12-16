# Sound Credit TV · Netcheck

Run a bidirectional LAN test from a phone or laptop. Schedule it off air. The last stage offers 100 Mbit/s **each way** plus overhead and can saturate a 100 Mb port. Use a trusted, isolated LAN. The HTTP controls and agent registration have no login or encryption. Restrict access with your firewall.

## Portainer on standalone Linux Docker

Build locally from this directory. To transfer offline, copy the tar file privately to each Docker host and load it there.

```sh
docker buildx build --platform linux/amd64,linux/arm64 --load -t netcheck:latest .
docker image save -o /tmp/netcheck.tar netcheck:latest
# On each destination
docker image load -i /tmp/netcheck.tar
```

Multi-platform loading requires the containerd image store. With a classic store, build and save one platform at a time using the destination architecture.

1. In Portainer choose Stacks → Add stack. Paste [docker-compose.yml](docker-compose.yml), leave forced image pulling off and deploy. The server stores history and settings in the named volume mounted at /data. Keep this volume across upgrades. Bind mounts must be writable by UID 65534.
2. Permit TCP 8080 for the UI and control connection, UDP 9201 for tests and UDP 9202 for audio timing. Host networking reduces NAT and scheduling overhead on Linux. Bridge mode also works with the commented port mappings. Preserve UDP port numbers. Docker Desktop adds a VM to the measured path.
3. Open http://SERVER-IP:8080 on the LAN. For packet loss and accurate jitter, run the same image on a second wired machine across the switches or uplink under test. Edit the address and name in [docker-compose.agent.yml](docker-compose.agent.yml) or run the following command.

```sh
docker run --rm --network host netcheck:latest agent --server http://192.168.1.10:8080 --name flypack
```

Choose the agent and press **Start test**. The phone controls the run. Self-loopback checks only the server. The browser target tests the device itself using paced WebSockets. Keep the tab foregrounded. TCP retransmissions hide network packet loss, so ignore browser loss fields in exports and graphs. Browser jitter includes timers and TCP buffering.

## Reading a run

Settings control duration, direction, rates and thresholds. Defaults are 10 seconds of idle probes followed by 20 seconds each at 5, 20 and 100 Mbit/s. Idle uses 64-byte UDP samples at 50/s per direction plus RTT probes. No audio stream runs during idle. Live graphs show interval samples. Expand a stage for details. Reopen saved tests in history or download all stages from [/api/results.csv](/api/results.csv).

* Down means server to agent. Up is the reverse. UDP rates count IPv4 and UDP headers, excluding Ethernet overhead. Browser rates count message bytes. The sender schedules packets by size and rate with bounded catch-up. OS wakeups can group packets or reduce achieved rate.
* UDP loss compares sent packets with unique arrivals. RTT uses echoed probes. Added latency is loaded p95 RTT minus idle median, floored at zero.
* Jitter averages the RFC 3550 running estimate over the stage. Each update moves 1/16 toward the absolute difference between receive and send spacing. PDV measures excess transit time above the stage minimum. Constant clock offsets cancel. Drift, clock steps and endpoint scheduling can affect results even with Linux kernel receive timestamps.
* Optional Dante-style timing adds 300-byte packets every millisecond (2.4 Mbit/s each way, DSCP EF). Late includes loss and estimated delay above the budget (default 1 ms). Delay uses half the minimum RTT plus PDV. The suggested buffer covers observed delay assuming symmetry. This synthetic stream cannot certify Dante, PTP sync or switch QoS.

The worst measured direction and metric determine each grade. Beyond the warning limit is a fail.

| Metric | Pass | Warn |
|---|---:|---:|
| Received / target | ≥97% | ≥90% |
| UDP loss | ≤0.1% | ≤1% |
| RTT p95 | ≤10 ms | ≤30 ms |
| Added latency | ≤5 ms | ≤20 ms |
| Jitter | ≤1 ms | ≤5 ms |
| Audio late | ≤0.001% | ≤0.05% |

## Local verification

```sh
go test ./...
docker build -t netcheck:dev .
docker compose -f docker-compose.e2e.yml up -d
# Wait for e2e-agent to register at http://127.0.0.1:18080
docker compose -f docker-compose.e2e.yml exec -T server /netcheck run --server http://127.0.0.1:8080 --agent e2e-agent
docker compose -f docker-compose.e2e.yml down
```

Add --dante=true to the run command to assess audio timing. CLI grades use exit codes 0 for pass, 1 for warn and 2 for fail.
