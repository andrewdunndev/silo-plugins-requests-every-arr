> Carried over from the original holyarrs plugin, whose code this capability runs.
> Where it differs, the [README](../../README.md) wins: **`approval_mode`** replaces
> `auto_approve`, and the plugin id, install and release steps are every-arr's.

# Silo Requests: HolyArrs

A Silo `request_router.v1` plugin that fulfills movie and series requests
through [HolyArrs](https://github.com/HolyArrs/HolyArrs)' native request API.
No Seerr, Overseerr, Jellyseerr, Radarr, Sonarr or Jellyfin is involved.

The plugin is a thin adapter:

- **Silo** owns the user-facing request lifecycle and approval.
- **HolyArrs** owns search, quality rules, downloads, imports, library and
  storage.
- The plugin turns each approved Silo request into a HolyArrs request ("ask"),
  approves it in HolyArrs when Silo has already approved it, and reports its
  state back to Silo.

```
Silo ──request_router.v1──▶ this plugin ──HTTP / X-Api-Key──▶ HolyArrs ──▶ downloaders ──▶ storage ──▶ Silo library scan
```

## Installation

1. **HolyArrs account.** Create a dedicated HolyArrs account for Silo (do not
   use the owner). Give it these permissions:

   | Permission | Needed for |
   | --- | --- |
   | `ask` | submitting requests (always) |
   | `approve` | approving requests in HolyArrs (when *Approve requests in HolyArrs* is on, the default) |
   | `ask_four_k` | 4K requests (when *This HolyArrs handles 4K requests* is on) |
   | `manage_library` | optional: listing Pick rules for the Pick rules selects |

   `auto_approve` / `auto_approve_four_k` are optional: with them HolyArrs
   approves the request itself while creating it, saving one call — but then
   HolyArrs uses its default Pick rules, so leave `auto_approve` off if you
   choose Pick rules below. Leave `settings` and admin rights off; the plugin
   does not use them.

2. **API key.** As that account, create an API key with the **read** and
   **write** scopes only. Scopes limit which routes a key reaches; the
   account's permissions above still decide what it may do.

3. **Silo.** Install the plugin and add a *HolyArrs Requests* connection with
   the HolyArrs base URL (e.g. `http://holyarrs:8080`, or the URL prefix
   HolyArrs is served under) and the API key. Use **Test** to check the key,
   permissions and quality mapping; it never submits a request.

## Connection settings

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `auto_approve` | switch | on | Approve the HolyArrs request when HolyArrs leaves it waiting. Silo has already approved it, so Silo stays the approval authority. Off: HolyArrs admins decide. |
| `supports_4k` | switch | off | Send 2160p requests to this connection. Off: 4K is never sent here, and never downgraded to HD. |
| `hd_quality` | select | `standard` | The HolyArrs quality line HD (1080p) requests are asked in. |
| `fourk_quality` | select | `4k` | The HolyArrs quality line 4K (2160p) requests are asked in. Only lines HolyArrs keeps as a copy of their own (4K, or an owner line marked so) are offered. |
| `movie_pick_rules` | select | `default` | The HolyArrs Pick rules (quality profile) HD movie requests are approved with. `default` keeps HolyArrs' request settings. |
| `show_pick_rules` | select | `default` | The same for HD series requests. |

### Pick rules (quality profiles)

The two Pick rules selects list HolyArrs' Pick rules for movies and for
series (`GET /api/v1/pick-rules`, which needs the `manage_library`
permission; without it the selects only offer *HolyArrs default*). The plugin
sends the choice as `pick_rules_id` when it approves an HD request. Because of
how HolyArrs approves:

- It applies only when **the plugin** approves the request, so
  `auto_approve` must be on and the HolyArrs account must **not** have the
  `auto_approve` permission (HolyArrs' own auto-approval uses its defaults).
  Save and **Test** refuse such configurations; an owner key gets a warning.
- **4K requests always use HolyArrs' 4K Pick rules**; HolyArrs ignores a
  choice for them. For a different 4K profile, add a quality in HolyArrs'
  request settings that is kept as its own copy and has those Pick rules,
  then pick it as `fourk_quality`. The same works for HD (`hd_quality`), and
  then holds even with HolyArrs' auto-approval.
- A request that HolyArrs had already approved (an existing request was
  joined) keeps the rules it was approved with; the target's message says so.
- If the title already has that copy, HolyArrs keeps it and says so; the
  message is passed on.

Silo request routes can override the selects per rule, e.g. Remux rules for
one routing rule's movies.

The quality selects list the lines the API key's account may ask for
(`GET /api/v1/asks/limit`). A line the account may use only for movies or only
for series is labelled so. Silo request routes can override any of these per
rule, as with the Seerr plugin.

Saving checks the values; when HolyArrs answers, it also checks the lines
against the account's. An unreachable HolyArrs does not block saving.

## How requests map

| Silo | HolyArrs |
| --- | --- |
| `movie` | ask `kind: "movie"`, `id: "tmdb:<id>"` (TMDB id required) |
| `series` | ask `kind: "show"`, whole show, `id` from TMDB, else TVDB, else IMDb |
| 1080p | `quality: <hd_quality>` |
| 2160p | `quality: <fourk_quality>` |

- Every (connection, quality) pair becomes its own HolyArrs ask, so HD and 4K
  are tracked, approved and reported independently. They run concurrently;
  one failing never affects the other.
- Requests are sent with `follow: false`, so they do not land on the
  integration account's HolyArrs calendar.
- The HolyArrs ask id is the target's external id and is kept even when
  approval fails.

### Approval

After creating the ask the plugin looks at its state:

- **approved / available** (HolyArrs auto-approved it, or it joined an
  approved ask): nothing more to do.
- **asked** and `auto_approve` on: the plugin calls
  `POST /api/v1/asks/{id}/approve` with `{}`, so HolyArrs uses its own
  library folder and pick-rule defaults. If approval fails (HolyArrs says to
  approve again when its metadata server was slow), the target stays queued
  with its id and the plugin retries on the next status check.
- **asked** and `auto_approve` off: stays waiting for a HolyArrs admin.

A turned-down ask is never approved: HolyArrs' approve route would re-approve
it and overrule the refusal. A 409 on approve means someone else decided
first; the plugin re-reads the ask and reports that decision.

If HolyArrs is set to skip titles on the owner's streaming services, approval
can turn the request down; Silo then shows it failed with HolyArrs' reason.

### Duplicates, retries and conflicts

HolyArrs itself makes requests idempotent: asking again for a title and
quality with an open ask joins that ask (`joined`/`already` in the answer)
instead of creating another. The plugin builds on that:

| HolyArrs answer | Plugin result |
| --- | --- |
| 201 / 200 with an ask | that ask, after checking it is for the same title and copy (4K vs HD) |
| 2xx without an ask id | looks the ask up; if none is found, `failed` until an admin checks HolyArrs (see below; never a target without a usable id) |
| 409 *already in the library, ready* | `completed`, no external id (HolyArrs made no ask) |
| 409 *in the library, still being got*, no open ask | the matching ask if one exists; otherwise `queued` without an id (see limitations) |
| other 409 (quality taken, already decided, part off …) | the open or available ask for exactly this title and quality, else `failed` with HolyArrs' reason. A 409 is not assumed to be a duplicate. |
| 400 / 401 / 403 / 404 | `failed` with a short reason |
| 429 (weekly request limit or a rate limit), or no connection could be made | retried by Silo (see below) |
| timeout, broken connection, 5xx, unreadable 2xx | looks the ask up (`GET /api/v1/asks`); if none is found, `failed` until an admin checks HolyArrs (see below) |

**Silo retries by itself only when HolyArrs surely made no ask.** The plugin
reads the account (`GET /api/v1/auth/me`) once per connection before it asks
for anything. If HolyArrs is down, too slow, answers 5xx or answers 429 there,
or if the ask itself cannot connect or is answered 429, `Fulfill` returns a
gRPC `Unavailable` error instead of failed targets. Silo then keeps the request
approved and submits it again with backoff (10 attempts over about six hours)
before it marks the request failed with the last reason.

**An ask that HolyArrs may have made is never submitted again by itself.** When
the answer to the ask is lost and the look-up does not find it, the target is
`failed` and says to check HolyArrs before pressing Retry. HolyArrs joins open
asks only: if an admin turned the ask down in the meantime, submitting it again
would make a new one, and with approval in Silo approve it.

Silo cannot retry one target of several, so when one call carries several
targets and any of them succeeded, was refused for good or may have been made,
the others are `failed` and an admin retries them.

Look-ups match kind, TMDB id (or the id the ask was made by) and quality line,
prefer open asks to available ones and newer to older, never reuse a
turned-down ask, and read at most 2,000 asks.

## Status

| HolyArrs | Silo status | Requester wording |
| --- | --- | --- |
| `asked` | queued | Awaiting approval |
| `approved`, adding | queued | Adding |
| `approved` / `searching` | queued | Searching |
| `approved` / `waiting` (nothing suitable found yet) | queued | Waiting for a release |
| `approved` / `not_out` | queued | Not out yet |
| `approved` / `waiting_on_admin` | queued | Needs an admin |
| `approved` / `not_kept` | queued | Not monitored |
| `approved` / `downloading` | downloading | (manifest default) |
| `approved` / `importing` | downloading | Importing |
| `approved` with a problem, or never added | failed | — |
| `available` | completed | — |
| `turned_down` | failed | — |
| ask deleted (404 to an authenticated key) | failed | — |

- The raw HolyArrs state is kept as the target's external status, e.g.
  `approved/downloading`.
- Waiting for a release, a release date or an admin is not a failure; Silo
  keeps polling. `not_kept` stays queued because an admin can switch
  monitoring back on.
- HolyArrs' own search text (`step.text`) is never forwarded: it can name
  releases or indexers.
- A read that fails transiently is left out of the answer, so Silo keeps the
  last status. A 404 counts as deletion only after `/auth/me` confirms the key
  still works; otherwise it is treated as transient.

## Known limitations

- **No download progress yet.** HolyArrs' ask steps carry no byte counts, and
  the plugin does not yet correlate `/api/v1/downloads` records with asks, so
  `reports_download_progress` is off and no percentage or ETA is reported.
- **Whole series only.** `supports_seasons` is off: series are requested whole,
  and Silo does not send season-only requests to this plugin. HolyArrs does
  support season and episode asks; enabling them needs season-numbering
  verification first.
- **One HolyArrs account.** Every request is made by the integration account.
  HolyArrs' per-person attribution (`via_plugin`, `X-Holyarrs-For-User`) is
  only available to plugins HolyArrs itself runs, with tokens it issues in
  memory; an outside service cannot use it.
- **No library folder choice, and no Pick rules choice for 4K.** HolyArrs
  ignores per-request Pick rules for 4K asks and in its own auto-approval
  (see *Pick rules* above); folders are left to HolyArrs' request settings.
- **Titles HolyArrs already manages without an ask.** When HolyArrs has the
  title in its library and is getting it, but no request tracks it, there is
  no id to poll. The target stays queued without an id; Silo's library
  presence check completes it once the media reaches Silo's library.
- **A HolyArrs request that another HolyArrs user made is joined.** When
  `auto_approve` is on and that request is still waiting, the plugin approves
  it, because Silo approved the same title and quality.
- **Owner keys.** With `auto_approve` off, the HolyArrs owner's requests are
  still approved by HolyArrs when its *owner auto-approve* setting is on. Use a
  dedicated account. **Test** flags other accounts holding `auto_approve`
  while the plugin's `auto_approve` is off.

## Build and test

```sh
go build ./...
go test ./...
go test -race ./...
```

Integration tests are opt-in and read-only (`/auth/me`, `/asks/limit`,
`/asks`); point them at an isolated HolyArrs test instance only:

```sh
HOLYARRS_TEST_URL=http://localhost:8080 HOLYARRS_TEST_API_KEY=hak_... \
  go test ./internal/holyarrs -run TestLiveHolyArrs -v
```

Reproducible release build for one platform (what CI runs):

```sh
GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
  go build -trimpath -ldflags="-s -w -X main.version=$(jq -r .version manifest.json)" -o dist/plugin-linux-amd64 .
```

Tagged releases (`v*`) build `plugin-linux-amd64`, `plugin-linux-arm64` and
`plugin-darwin-arm64` with `checksums.txt`, following the Seerr plugin's
release workflow.

See [`docs/API_COMPATIBILITY.md`](docs/API_COMPATIBILITY.md) for the HolyArrs
and SDK contracts the plugin relies on, and
[`IMPLEMENTATION_STATUS.md`](IMPLEMENTATION_STATUS.md) for progress and
decisions.

## Credits

Derived from [silo-plugins-requests-seerr](https://github.com/Silo-Community/silo-plugins-requests-seerr)
(AGPL-3.0); its history is kept in this repository.

## License

Licensed under AGPL-3.0. See [`LICENSE`](LICENSE).
