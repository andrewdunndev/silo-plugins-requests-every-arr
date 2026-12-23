# API compatibility

What the plugin relies on, where it was verified, and what it deliberately does
not use, per backend. Each backend's source is the source of truth where its
API documentation is incomplete.

## Verified against

| Component | Version / commit |
| --- | --- |
| Silo Plugin SDK | `v0.40.0` plus the requester-options commits, from the fork branch `grtn91/requester-options-v0.40` (`9b38d3d`), pinned with a `replace` in `go.mod` until upstream releases it |
| Silo Server (host behaviour) | branch `grtn91/request-requester-options` (`e7ef0913f`) for request options; routing keys from the same branch |
| HolyArrs | 1.3.27 (`e1ad12bd`); Library folders and storage groups checked against `grtn91/feat/1535-priority-based-storage-allocation` (`b03e9ed5`) |
| Seerr backend code | silo-plugins-requests-seerr `b03bceb` (profile, folder and choosers) |
| Radarr/Sonarr backend code | silo-plugins-requests-arr `697ae8a` (v0.1.12) |
| HolyArrs backend code | silo-plugins-requests-holyarrs `91e1b65` |

## Silo request options

The plugin declares `request_router.requester_options` (SDK fork; see above).
Silo offers each listed field's `ListConfigOptions` choices to the requester
or the approving admin, as the field's "chosen by" select says, and writes the
pick into `RouterConnection.config[field]` before `Fulfill`. The plugin reads
its config as always. Older Silo hosts ignore the declaration (or refuse a bare
binary that carries it; see the SDK's `docs/compatibility.md`).

| Capability | Fields | Chooser selects |
| --- | --- | --- |
| `seerr` | `radarr_profile_id`, `radarr_root_folder`, `sonarr_profile_id`, `sonarr_root_folder` | `radarr_profile_chosen_by`, `radarr_folder_chosen_by`, `sonarr_profile_chosen_by`, `sonarr_folder_chosen_by` |
| `radarr`, `sonarr` | `quality_profile_id`, `root_folder` | `quality_profile_chosen_by`, `root_folder_chosen_by` |
| `holyarrs` | `movie_pick_rules`, `movie_library_folder`, `show_pick_rules`, `show_library_folder` | `*_chosen_by` of each |

Every choice a field lists is open to every requester. With approval in Seerr
or HolyArrs, the chooser selects must stay on Admin (Validate refuses
anything else): those backends' own admins pick there.

## Radarr / Sonarr (`radarr`, `sonarr`)

Unchanged from silo-plugins-requests-arr: `GET /api/v3/system/status`
(service detection), `/rootfolder`, `/qualityprofile`, `/tag`,
`/language` (Sonarr v5), `/movie/lookup/tmdb`, `/series/lookup`,
`POST /movie`, `POST /series`, `PUT /series`, `/queue/details`,
`/command`. Each capability pins `service_kind` (`radarr` or `sonarr`) and
refuses a server of the other kind in ListConfigOptions, TestConnection and
Validate. Silo routing sets and reads `service_kind`, `is_default`,
`is_default_4k`, `is_4k`, `anime_enabled` and `anime_*`
(`silo-server/internal/requests/routing.go`), so those keys keep their names.

`quality_profile_id` is a string property (a requester option must be); the
plugin also reads the number older configs stored. A profile or folder picked
by a requester or approver is checked against `/qualityprofile` or
`/rootfolder` before the add; a stale pick fails that target.

## Seerr (`seerr`)

Unchanged from silo-plugins-requests-seerr `b03bceb`: `GET /api/v1/auth/me`,
`/service/{radarr|sonarr}`, `/service/{kind}/{id}`, `/user`, `POST /user`,
`POST /api/v1/request`, `GET /api/v1/request/{id}`, `/request?take=…`,
`/{movie|tv}/{tmdb}`. `approval_mode: seerr` creates mapped users with
REQUEST (and REQUEST_4K) only, so requests stay pending (`status: 1`) until a
Seerr admin approves them; the plugin reports them queued with the wording
"Awaiting approval". Seerr user ids are local to one Seerr, so the requester
is looked up (or created) on each connection's own Seerr.

Error text: HTTP errors from Seerr, Radarr, Sonarr and HolyArrs reach Silo
(and logs) as the status code with a locally written explanation; backend
response bodies are never passed on. HolyArrs' `notice` and `problem` texts,
which the plugin passes on on purpose, are scrubbed of credential-like
strings and of the connection's key. HTTP clients refuse redirects to another
scheme, host or port, so the API key is never sent to another origin.

## HolyArrs (`holyarrs`)

## HolyArrs

All paths are under the configured base URL. Every call sends `X-Api-Key` and
`Accept: application/json` (the SDK `httpclient`); writes send
`Content-Type: application/json`. Errors are `{"error": "..."}`
(`core/webserver/respond.go` `Fail`).

| Call | Scope | Permission | Source | Used for |
| --- | --- | --- | --- | --- |
| `GET /api/v1/auth/me` | read | signed in | `accounts/signin.go` `me` | TestConnection; Fulfill, before it asks for anything; confirming a 404 means deletion |
| `GET /api/v1/asks/limit` | read | `ask` | `requests/routes_asks.go` `askLimit` | quality options and validation |
| `POST /api/v1/asks` | write | `ask` | `routes_asks.go` `makeAsk`, `ask.go`, `ask_shows.go` | Fulfill |
| `GET /api/v1/asks?kind=&limit=&offset=` | read | signed in | `routes_asks.go` `listAsks` | reconciling ambiguous outcomes |
| `GET /api/v1/asks/{id}` | read | signed in | `routes_asks.go` `getAsk` | CheckStatus |
| `POST /api/v1/asks/{id}/approve` | write | `approve` | `routes_asks.go` `approveAsk`, `approve.go` | approval |
| `GET /api/v1/pick-rules` | read | `manage_library` | `downloads/routes_pick_rules.go` `listPickRules` | Pick rules options and checks (optional) |
| `GET /api/v1/library-folders` | read | `manage_library` | `library/routes_folders.go` `listFolders` | Library folder options and checks (optional) |

Permissions are from `accounts/scopes.go` (`RoutePerms`), scopes from
`accounts/scope_routes.go` and `core/webserver/caller.go`.

Not used: `GET /api/v1/settings/asks` (needs the `settings` permission; the
plugin needs nothing from it that `/asks/limit` does not give, and least
privilege wins), `GET /api/v1/asks/{id}/parts`, `GET /api/v1/downloads`
(`manage_library`) and `GET /api/v1/downloads/view` (progress is not
implemented yet).

### `/auth/me`

`{"id", "name", "via", "role", "perms": [effective permissions], ...}`. The
plugin accepts only `id > 0` and `via == "api_key"`: an HTML login page, a
proxy page, malformed JSON, an anonymous identity or a local-network session
(`via: "local_network"`, the key was not what let the call in) all fail.

### `POST /api/v1/asks`

Body sent: `{"id": "tmdb:693134", "kind": "movie"|"show", "quality": "<line>", "seasons": [2, 3], "follow": false}`,
with `seasons` only when Silo names seasons.

- Movies accept only `tmdb:`; shows accept `tmdb:`, `tvdb:`, `tvmaze:`,
  `imdb:`. The plugin sends Silo's `tmdb`, else `tvdb`, else `imdb` (`tt…`).
- `quality: "4k"` is the same as `four_k: true` (`makeAsk`).
- Omitting `seasons` asks for the whole show. Season behaviour was checked
  against HolyArrs 1.4.12 (`def912d09`): numbers are those of the show details
  source, TMDB by default (`shows/add.go` `LookupShow`); a number it does not
  list is a 400 (`pickSeasons`); for a show in the library the ask has only the
  seasons not kept up to date (`notKept`); a waiting ask is widened
  (`joinWider`), an approved one that lacks a season is left and a new ask made.
  A new ask can have fewer seasons than were sent, but never episodes. A waiting
  ask for single episodes only does not take the seasons (`widen` reads its
  empty season list as the whole show), so the answer is still for those
  episodes and the plugin refuses it.
- 201: new ask. 200: an open ask was reused, with `joined` (the account was
  added) or `already` (the account had asked). Body:
  `{"ask": View, "joined": bool, "already": bool}`.
- Open-ask reuse (`ask.go` `askSQL`, `ask_shows.go` `openShowAsks`): same kind,
  title and line; lines on the main copy share one open ask, so a joined ask's
  `quality` can be another main-copy line. 4K and other lines kept as their
  own copy never share.
- 409 with `{"error", "title_id", "ready", "server"?}`: the title (that copy)
  is already in HolyArrs' library (`InLibraryError`). `ready` means a file is
  there; `server` names a media server that holds it. No ask is created.
- 409 without `title_id`: already decided, asked again, quality taken, part
  switched off, album errors (`askError`).
- 429 with `Retry-After` and `{"error", "retry_at", "per_week", "kind"}`:
  weekly limit (`LimitError`); an account with `approve` has none. The plugin
  tells it from a proxy's 429 by `per_week`, and returns `Unavailable` for both
  so Silo submits again.
- An account with `auto_approve` (and `auto_approve_four_k` for 4K) has its
  ask approved inside the call (`ask.go` `autoApproves`), with default options.

### `GET /api/v1/asks/{id}` — `View` (`requests/views.go`)

Fields read: `id`, `kind`, `tmdb_id`, `ref`, `seasons`,
`episodes`, `future_only`, `four_k`, `quality`, `state`
(`asked|approved|turned_down|available`), `title_id`, `step` (`kind`:
`searching|downloading|importing|waiting_on_admin|waiting|not_out|not_kept`,
`text` for approvers only), `problem`, `adding`, `mine`. HolyArrs shows an
approved ask as Failed when `!adding && (title_id == null || problem != "")`
(`remove.go` `Failed`). 404 means gone, or not visible to an account that
neither asked nor approves.

### `GET /api/v1/pick-rules`

`{"pick_rules": [{"id", "name", "kinds": ["movie"|"show"|"music"], "preset", "in_use"}]}`.
Music rules never fit a movie or show (`library.PickRulesFor`).

### `GET /api/v1/library-folders`

`{"library_folders": [{"id", "path", "kind": "movie"|"show"|"music", "label", "free_space", "health", "look_only", "storage_group"?}]}`.
Look-only folders take no new titles and are not offered. `storage_group`
(storage-groups branch) names the turned-on group a folder is in.

### `POST /api/v1/asks/{id}/approve`

Body `{}`, or `{"pick_rules_id": n, "library_folder_id": n}` with what the
connection (or the requester or approver, through Silo request options)
picked, for HD asks only. `library_folder_id` 0 is left out, so HolyArrs
uses its request settings, or its storage groups when they are on. HolyArrs
puts a 4K ask in a supplied folder ahead of its 4K folder (`fourKPlace`), so
4K asks, and asks in the line the connection uses for 4K, are approved with
an empty body. With storage groups on, a `manual` group answers 409 with
`{"error", "storage_group", "choices"}` when nobody picked a folder; the
plugin keeps the target queued and says who can pick one. HolyArrs applies `pick_rules_id` to main-copy asks only
(`askedRules`: "on a main copy the approver's own Pick rules win");
`fourKPlace` overwrites it for 4K asks, and auto-approval at ask time passes
no options at all. When the copy already exists it is kept and `notice` says
so. Accepts
asks in `asked` **and `turned_down`** (`approve.go` `decideAsk`), so the plugin
only approves asks it saw in `asked`, on a read made right before the call.
The body has no way to say which version of the ask is meant (`decideAsk`
reads it anew), so a change after that read is approved too. 409 `ErrNotOpen`: decided first by
someone else. 503 `ErrNotAddedSlow`: the metadata server was slow; the ask is
back to `asked` and should be approved again. The approval may turn the ask
down instead when the title streams on the owner's services (`notice` in the
answer). Adding the title continues server-side after the caller disconnects
(`context.WithoutCancel`), for up to two minutes. HolyArrs writes `approved`
first and puts the ask back to `asked` when adding fails, so an approved ask
that is still `adding` is not taken as settled.

Retries: Silo's status poll sends the connection's saved config, without
route overrides or request picks (`silo-server/internal/requests/service.go`,
CheckStatus `Config: in.PluginConfig`). Fulfill therefore records an approval
it could not settle in the target's external id,
`<ask id>~a<pick rules id>.<library folder id>.<h|k>.<quality line>`; a plain
`<ask id>` is only read. This includes an ask Fulfill joined that is still
being added, since HolyArrs may roll it back. CheckStatus approves a marked
ask with exactly the recorded body, after checking kind, title, tier and
quality line, and drops any id that matches neither form (a 4K marker with
options included). An ask the request's own ids cannot identify again (for
example a TVDB-only request joined to an ask made by TMDB) gets no marker;
its message says to approve it in HolyArrs. The marker is never sent to
HolyArrs. A marked target whose ask no longer matches is neither reported nor
approved; its last status stands. Unknown ask states and step names reach
Silo as `unknown` unless they look like plain state names.

Known gaps, accepted: the plugin does not fingerprint a HolyArrs instance, so
a connection repointed at another HolyArrs whose ask with the same id is for
the same title and line would be approved there with the recorded options.
And an ask an admin moved to another main-copy line while it was being added
can roll back to its first line, which no longer matches the marker; approve
that one in HolyArrs.

Race: `decideAsk` approves `turned_down` asks too and the approve call has no
expected-state precondition, so an approval sent while an admin turns the ask
down can overrule the turn-down. Fixing that needs an upstream option (see
below).

## Silo SDK / host

- Statuses: `queued | downloading | completed | failed`. `completed` and
  `failed` are final for the host (`silo-server/internal/requests/service.go`
  `applyTargetStatuses`); a failed target can be retried by an admin, which
  calls Fulfill again.
- A gRPC error from Fulfill (`submitApprovedRequest`, `maxSubmitAttempts`,
  `submitBackoff`) keeps the request approved and submits it again, 10 attempts
  with backoff over about six hours. No target of that call is recorded.
- Qualities: the host sends `1080p` and `2160p` with `is4k`.
- External ids: `tmdb` (number), `tvdb` (number), `imdb` (`tt…`).
- A target may carry no external id; CheckStatus then cannot report on it,
  and the host's presence backstop completes it when the media arrives.
- Request router RPCs are bounded by the host at 60 s
  (`DefaultRequestRouterTimeout`); the plugin budgets writes to at most two
  thirds of what is left so a reconcile can follow a lost answer.
- `RequestStatusWording`: label ≤ 24, detail ≤ 140 characters, one line; the
  tests check every wording with the SDK's own validator.

## Upstream changes

None are required for the MVP. Two would enable later phases:

1. **Delegated user attribution (HolyArrs).** HolyArrs attributes plugin
   requests to people only for plugins it launches itself, through in-memory
   `hap_` tokens (`accounts/plugin_tokens.go`, `HOLYARRS_PLUGIN_TOKEN`) and the
   `X-Holyarrs-For-User` header for people who linked that plugin
   (`accounts/plugin_links.go`). An outside service such as Silo has no way to
   obtain such a token. A backwards-compatible option would be an API-key
   capability to act for linked people, reusing the existing link codes and
   `RoutePerms` checks. An upstream issue would be needed; none was opened.
2. **Progress (optional).** `GET /api/v1/downloads/view` is readable with
   `ask` alone but correlating a download with an ask means joining slots,
   items, versions and seasons the response may not expose. A per-ask
   download summary (bytes total/left, ETA) on the ask view would make this
   exact. Needs investigation before any issue.
3. **Approve only a waiting ask (HolyArrs).** An optional precondition on
   `POST /api/v1/asks/{id}/approve`, such as `{"expect_state": "asked"}`
   answering 409 otherwise, would close the approve/turn-down race above.
   Draft issue text is below; it has not been filed.

> **Approve: optional expected-state precondition**
>
> `POST /api/v1/asks/{id}/approve` approves asks in `asked` and in
> `turned_down` (`approve.go` `decideAsk`). An integration that approves on
> another system's behalf (Silo approves, then the plugin approves the ask)
> reads the ask, sees `asked`, and approves. If an admin turns the ask down
> between the read and the approve, the approve overrules that decision.
> Proposal: accept an optional `expect_state` in the body; when present and
> the ask's state differs, answer 409 `ErrNotOpen` without changing the ask.
> Existing callers send no field and keep today's behaviour.
