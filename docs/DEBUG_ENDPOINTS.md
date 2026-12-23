# Debug endpoints

Some endpoints exist only to inspect the internal state of a running
Cluster Health Analyzer (CHA). They are **not part of the supported API**:
their shape can change at any time, and they are compiled out of production
binaries.

## `/debug/incident-state`

Returns the processor's matcher snapshot as JSON. It is the
tool for understanding the **matcher lifecycle**: which incidents exist,
which matchers (label selectors and temporal windows) they carry, how their
time references move, what gets pruned, and what a live rules reload
regenerates.

### Availability

The endpoint is included only with incident detection enabled in `testonly` builds:

```sh
make build-dev-image  # dev container image — includes the endpoint
make build            # production binary — endpoint absent (no-op registration)
```

The endpoint inherits the same TLS, authentication and authorization settings
as `/metrics`. Follow the [local startup procedure](incident-rules-config-map.md#namespace-selection)
instead of plain `make run`. The development bypass disables authentication
and authorization; use it only in an isolated environment.

To check which flavor a binary is, run `cluster-health-analyzer version`:
it prints the version and `dev build` (testonly tag, endpoint included) or
`production build` (endpoint absent). This also works on a binary extracted
from a container image.

### Response

`GET /debug/incident-state` returns one object with three arrays:

| Field | Meaning |
|---|---|
| `groups` | Registered matchers in `Groups`, one entry per matcher (an incident typically has several). |
| `assignments` | Recovered or reload-preserved alert-to-incident assignments, with the exact labels that anchor them. |
| `forced_roots` | Synthetic anchors for recovered or reload-preserved incident IDs, not registered matching candidates. |

Each entry in `groups`:

| Field | Meaning |
|---|---|
| `group_id` | May be empty or equal to `root_group_id`, even for regenerated label selectors. It does not identify a root. |
| `root_group_id` | The incident ID the matcher belongs to (`group_id` in `cluster_health_components_map`). |
| `strategy` | The rule and strategy that produced the matcher: `rule_name`, `priority`, `operator` (`exact`, `allOf`, `anyOf`, or empty for time-only), `keys`, `within`, `retention`, `from`, `expand`. |
| `start`, `modified`, `end` | The matcher's timeline, as maintained by processing. |
| `reference_time` | The time `within` is measured from: `end` for `from: end` strategies, `modified` for `from: start`. Zero for matchers without a strategy (for example synthetic forced roots). |
| `selectors` | Label selectors of the matcher, as label/value maps. Absent for time-only matchers, which accept any alert within their window. |

Each entry in `assignments`:

| Field | Meaning |
|---|---|
| `labels` | Complete alert labels used to match the assignment over its time range. |
| `start`, `end` | Time range the assignment covers. |
| `incident_id` | The incident the alert is anchored to. |

### How to read the lifecycle

The snapshot does not include the previous poll's live assignment memo or
prove that polling is up to date. After local startup, compare snapshots in
another terminal to infer transitions:

```sh
watch -n 5 'curl -sk https://localhost:8443/debug/incident-state | jq'
```

What to look for:

- **Incident creation** — a new `root_group_id` appears with its initial
  matchers. Time-only matchers show no `selectors`.
- **Window movement** — when a matcher is updated, its `reference_time` follows
  `modified` (`from: start`) or `end` (`from: end`).
  A matcher stops moving once no observation updates it, even if the incident
  is still active through other matchers or forced assignments. Compare the
  registered matcher's reference, not just the synthetic forced root's times;
  see the [known reload limits](incident-rules-config-map.md#reload-implementation-and-limits).
- **Pruning** — a group disappears once its reported `retention` has elapsed
  from its reference time. The baseline is `max(24h, within)` or
  `max(120h, within)` for exact; exact alternatives sharing a timeline retain
  the longest lifetime among them. See
  [retention and pruning](incident-rules-config-map.md#retention-and-pruning).
- **Rules reload** — when the processor adopts changed rules, it preserves
  known firing incidents and regenerates eligible matchers at adoption time.
  A new time-only matcher can [absorb other alerts](incident-rules-config-map.md#temporal-absorption-after-a-reload)
  within its window.
- **Restart** — `assignments` shows which historical alert-to-incident
  assignments were recovered from `ALERTS` and
  `cluster_health_components_map` history.

### Implementation notes

- The snapshot is a deep copy taken under a read lock; it is safe to poll
  while processing runs, and it never mutates processor state.
- The payload is debug output, not a contract: fields are added or renamed
  as needed.
- Source: `pkg/processor/state_snapshot.go` (snapshot types),
  `pkg/server/incident_state_testonly.go` (handler, `testonly` tag),
  `pkg/server/incident_state.go` (no-op stub for production builds).
