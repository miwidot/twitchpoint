# Twitchpoint for Stream Deck

Six keys that show what your Twitchpoint instance is doing. They refresh every
60 s while a drop is being farmed and every 5 min while nothing is targeted
(both configurable). Pressing any of them refreshes immediately.

| Key | Shows | Example |
| --- | --- | --- |
| **Watching** | Channel holding the drop slot (or the first watched channel) + its game | `xQcOW` / Escape from Tarkov |
| **Drop Progress** | Minutes on the drop being farmed + bar | `56/120` |
| **Drop Position** | Which watch-time drop of the campaign this is | `4/5` |
| **Next Drop** | The drop after this one and its progress | `Weapon Skin` / 56/240m |
| **Campaign ETA** | Watch time until every reachable drop is earned, and the local clock time | `3h 04m` / ≈ 10:47 PM |
| **Next Game** | Next game with a running campaign, ranked by your wanted-games order. A live channel ("queued") beats a campaign nobody is streaming ("nobody live"). Games with no campaign are never shown. | `Marvel Rivals` / queued · #2 |

All keys share one HTTP request per interval against `GET /api/streamdeck`.

**Languages:** English, German, French, Spanish, Japanese, Korean, and Chinese
(Simplified and Traditional). The plugin follows Stream Deck's language
setting. Key text is in `src/strings.ts`, action names/tooltips in
`i18n/manifest.json` (regenerate the `<lang>.json` files with
`npm run locales`; `npm run build` does it too), settings-page text in
`ui/settings.html`. The translations were not reviewed by native speakers;
PRs welcome.

## Install

**Prebuilt:** double-click `com.twitchpoint.streamdeck.streamDeckPlugin`
(from the PR / release). Stream Deck 7.1+ on Windows 10+ or macOS 12+.

**From source:**

```bash
cd streamdeck
npm ci
npm run build
npx streamdeck link com.twitchpoint.streamdeck.sdPlugin   # dev install
# or: npm run pack   -> dist/com.twitchpoint.streamdeck.streamDeckPlugin
```

Then drag the keys from the **Twitchpoint** category onto your deck. Set the
server URL once in any key's settings; it's shared by all keys. The default,
`http://127.0.0.1:8080`, is right when Twitchpoint runs on the same PC. If it
runs on another machine (a Pi, a NAS), enter that machine's LAN address, e.g.
`http://192.168.1.50:8080`.

**Prime sub highlight (optional, per key, off by default).** Tick "Highlight
when free Prime sub is ready" in a key's settings and that key gets a thick
blue band along its top while your free Prime Gaming channel sub can be
spent. Twitchpoint only reads this from Twitch (about every 15 minutes); it
never subscribes for you. Needs a Twitchpoint build with the `prime` field in
`/api/streamdeck`.

## Server requirements

* Same PC: nothing to do, the default `web_bind` (`127.0.0.1`) works.
* Another machine: set `"web_bind": "0.0.0.0"` in that machine's
  `config.json` (the default is localhost-only, also inside Docker). If you can
  open the dashboard from your PC's browser, this is already done.
* Like the rest of the web API, `/api/streamdeck` has no authentication.
  With `web_bind` set to `0.0.0.0`, anyone on your network can read what it
  returns: watched channels, drop progress, and your Prime sub status and
  sub end dates. Bind to a specific interface IP, or keep the default, if
  that matters to you.
* `/api/streamdeck` is new. Against an older Twitchpoint
  build the plugin falls back to `/api/drops` + `/api/channels`, but then
  **Next Drop shows `n/a`** and **Campaign ETA only covers the current
  drop** (its label switches to "THIS DROP"), because the old endpoints don't
  expose per-drop data.

## Web demo

`npm run demo:build -- <folder>` bundles the plugin for the browser demo at <https://fadingtojosh.github.io/streamdeck-plugins/twitchpoint/demo/>. Point it at a checkout of [streamdeck-plugins](https://github.com/FadingToJosh/streamdeck-plugins): `npm run demo:build -- ../../streamdeck-plugins/twitchpoint/demo` (from this folder). Rebuild it after changing how keys look or behave.

Only the Stream Deck SDK is replaced. The page answers the poller's `fetch()` calls with a pretend Twitchpoint server.

## How the numbers are computed

`internal/drops/outlook.go` works from the cached inventory:

* Twitch credits every un-gated drop of a campaign **at the same time**, so
  the campaign ETA is the latest finish across drops, not the sum of the gaps.
  A drop gated behind a precondition only starts once that precondition is
  earned, so chained campaigns *do* add up.
* Live websocket minutes for the current drop are applied to the other
  un-gated drops too, so the ETA moves between inventory refreshes.
* Sub-only drops and drops whose precondition is sub-only are excluded
  (`unreachable` in the JSON). The ETA turns amber with "ends before!" when
  continuous watching would still overrun the campaign's end.
* ETA assumes the farmer stays on this campaign. If a higher-priority game goes
  live, it switches and the ETA is wrong until it comes back. That is a
  limitation of predicting anything here, not a bug.
