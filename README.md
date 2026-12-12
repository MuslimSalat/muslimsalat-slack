# MuslimSalat and GlobalQuran for Slack

Two Slack apps, each with its own name, icon, commands and listing, served by this one Go service:

| App | What it does | Install | Manifest |
|---|---|---|---|
| **MuslimSalat** | Prayer times from your local mosque's own timetable, a message at each prayer, Ramadan, the Qibla | [Add to Slack](https://slack.muslimsalat.com/slack/install) · [slack.muslimsalat.com](https://slack.muslimsalat.com) | [`slack/manifest.yml`](slack/manifest.yml) |
| **GlobalQuran** | The Quran in Arabic with 100+ translations, read on with a click, share in a channel, a verse of the day | [Add to Slack](https://slack.globalquran.com/slack/install) · [slack.globalquran.com](https://slack.globalquran.com) | [`slack/globalquran-manifest.yml`](slack/globalquran-manifest.yml) |

Free and open source, with no account to create. A workspace can install either app, or both.

---

## MuslimSalat: what it does

**For each person.** In the app's **Home** tab, set your city and click **Turn on reminders**. At each prayer time you get a direct
message from MuslimSalat, for example "🕌 It's time for Dhuhr · 12:04 pm in London, UK". The message also says whose timetable it
is, and has a **Play the adhan** button and a **Pause for today** button. In the Home tab you can also:

- pick which prayers you get (Sunrise is a silent notice, off by default),
- add a notice 5 to 30 minutes before each prayer,
- choose the Ramadan Suhoor reminder (15, 30, 45 or 60 minutes before Imsak) and Iftar,
- turn on a Friday reminder to read Surah al-Kahf,
- set your language (39), a 12 or 24 hour clock, and a Hijri adjustment of ±2 days.

**For a channel.** In a team or mosque channel, `/salat channel` opens a form with the place, prayers and options. The app then
posts a reminder there at each prayer, for everyone, and says in the channel who turned it on.

| Command | What you get |
|---|---|
| `/prayertimes [place] [tomorrow\|friday\|2027-02-08]` | The day's six times with the next prayer marked. On Friday, Dhuhr shows as Jumu'ah; in Ramadan it adds Suhoor and Iftar. |
| `/nextprayer [place]` | The next prayer and how long until it. |
| `/qibla [place]` | Bearing from true north, the compass point, the distance to the Kaaba, and MuslimSalat's astrolabe compass. |
| `/ramadan [place]` | During Ramadan: the day count, today's Suhoor end (Imsak and Fajr), Iftar and tomorrow's times. Before it: the expected start and the first day's times. |
| `/hijri [date]` | The Hijri date, with your moon-sighting adjustment. |
| `/salat` | Help, and settings in words: `place London`, `on`, `off`, `pause`, `resume`, `test`, `channel [off]`. |

Answers are private to the person who asked (ephemeral). Each has a **Post in channel** button that shares the same answer
with everyone.

Without a place, a command uses your saved place. If you have none, it uses the city of your Slack profile's time zone and
says so (for example "Using *London* from your Slack time zone"). Reminders are never sent to a guessed place. They wait until
you choose one, and the place form is filled in with the time-zone city for you to confirm.

## GlobalQuran: what it does

One command, `/quran`, and a Home tab.

| Command | What you get |
|---|---|
| `/quran 2:255 [translation]` | The Arabic and a translation, up to 10 ayahs, with ◀ ▶ that read on into the next surah. The Arabic and the translation are separate blocks, so each is laid out in its own direction. |
| `/quran 36` · `/quran` | The start of a surah · today's verse (the date where you are). |
| `/quran translation ur.jalandhry` · `/quran translations` | Your translation from now on · the list of translations by language. |
| `/quran daily 7` · `/quran daily off` | In a channel: the verse of the day there every day at 07:00, on the clock of the person who set it. In a direct message: for you, in your messages with GlobalQuran. |
| `/quran help` | All of the above. |

**Home tab:** today's verse in your translation, a translation menu (every translation in your language, then the usual
one of each other language), **Daily verse by direct message** with an hour menu (in your Slack time zone), and the
channels that get a daily verse, each with **Stop**. Answers are private, with **Post in channel**, as in MuslimSalat.

## Research: what fits Slack best

The research was done on 11 December 2026 from Slack's developer docs (docs.slack.dev), the Slack Marketplace and GitHub.

### Reminders per person or per channel? Both, with the person first

- **Per person, by direct message** is the main feature. Muslims at work often sit in different cities and time zones,
  and each follows their own mosque. Prayer reminders are personal: one person prays Asr Hanafi, another wants no Fajr
  message, a third is travelling.
  - A DM from the app lands in the app's Messages tab. It notifies only that person and respects their own Slack
    notification and Do Not Disturb settings.
  - Posting to a user ID needs only `chat:write`, so it needs no `im:write`.
- **Per channel** is for a mosque's workspace, an Islamic society, or a team's `#prayer` channel where a shared reminder
  is wanted. A channel reminder has its own place and options, and the app posts in the channel who turned it on or off,
  so nobody is surprised.
- Both share the same planner, so a channel reminder costs no more than a person's.

### Posting from our own scheduler, or `chat.scheduleMessage`? Our own scheduler

`chat.scheduleMessage` can target a DM, up to 120 days ahead, with at most 30 messages per 5 minutes per channel. It
would spread Slack calls ahead of time. But it fits these reminders badly:

- **Every settings change would have to find and delete messages already queued.** That includes turning prayers off,
  pausing for today, moving city, a Hijri adjustment, a Ramadan start, and a mosque updating its timetable. The app
  would need a `chat.deleteScheduledMessage` for each, and every failed delete becomes a reminder sent to someone who
  said stop.
- **Uninstalls leave queued messages** behind the revoked token, and the app cannot clean them up any more.
- **The times are only known a month at a time** from the mosque timetable, so it would need a rolling refill job anyway.

So, like the Discord bot, the app plans every event of the next 26 hours from cached timetables. It sleeps until the next
event and posts with `chat.postMessage` when the time comes. A change takes effect within seconds, and "pause for today"
is one row in the database. The trade-off is a burst at popular times, for example everyone in London at Dhuhr. That is
handled by a queue per workspace at 4 posts a second (240 a minute, under Slack's limit of several hundred a minute per
workspace), a global limit, and `Retry-After` on HTTP 429. Workspaces never wait for each other. A workspace with 1,000
people in one city gets everyone's reminder within about 4 minutes, and a typical workspace within seconds.

### What the App Home tab holds

1. Today's six times for your place, with the next prayer marked and the time left, whose timetable it is, the local time,
   and the Qibla. During Ramadan it adds Suhoor and Iftar. A **Change place** button opens the place form, which has
   the city, the timetable ("Automatic: my local mosque" or one of the 67 methods) and Asr ("Automatic", Standard or Hanafi).
2. **Reminders by direct message**: on or off, a checkbox for each prayer, a notice before each, the Ramadan Suhoor
   reminder, Ramadan and Friday al-Kahf switches, **Pause for today** or **Resume**, **Send me a test reminder**, and
   **Listen to the adhan**.
3. Language, clock and Hijri adjustment.
4. The workspace's channel reminders and daily verses, each with a **Stop** button.
5. The commands, and links to support and privacy.

"Snooze today" is the quiet-hours option. Its pause ends at midnight at the person's place. Per-prayer checkboxes cover the
"no Fajr message" case. A full quiet-hours range was left out: Slack's own Do Not Disturb schedule already does that, for
every app.

### Commands and the daily verse

MuslimSalat has six commands (`/prayertimes`, `/nextprayer`, `/qibla`, `/ramadan`, `/hijri`, `/salat`) and GlobalQuran one
(`/quran`), so the two apps never claim the same command in a workspace that installs both. Each answers within Slack's 3
seconds. If the API is slow, the app acknowledges at once and answers through `response_url`. The daily verse is the same ayah
for everyone on a given date, from a fixed shuffle of all 6,236 ayahs, so one API call serves every channel. GlobalQuran has
no place, so a daily verse is posted at the chosen hour of the time zone in the Slack profile of the person who set it.

### Islamic apps already in Slack, and where they fall short

Checked on 11 December 2026. In the Slack Marketplace, a search for "quran" finds no app. "prayer", "salah", "muslim" and
"islam" all find the same two apps.

| App | What it does | Gaps |
|---|---|---|
| [Muslim Prayer Reminder](https://slack.com/marketplace/A09AHEZ2LUE-muslim-prayer-reminder) (Khaled Abdelfattah; says "100+ active installs") | Reminders by DM or in a channel, an alert before the adhan, a "Praying" status, a daily hadith or ayah | No local mosque timetables, and calculation methods are not named (they are a feature request on its support page). No Quran lookup. Hosted on onrender.com, with a Gmail address as its security contact. |
| [Fajr Calendar](https://slack.com/marketplace/A09P7UPS02G-fajr-calendar) (Blink22) | Personal reminders, a praying status, scheduling around prayers, adhkar | Mainly a funnel for its calendar product, with the AI planner behind Premium. Method not named. No Quran, no channel reminders. |
| [adhan-app-for-slack](https://github.com/NurdinDev/adhan-app-for-slack) (GitHub, 9 stars, not listed) | Several methods, a time zone per user, Arabic and English | Checks every 30 minutes and only sends to users who show as active, so reminders can be up to 30 minutes late. Self-host only. |
| [SlackAdhan](https://github.com/aluay/SlackAdhan) (GitHub) | A times lookup | No reminders; 4 commits. |

What MuslimSalat does better, or that the others lack:

1. **The local mosque's timetable.** No other Slack app has it. Every answer and reminder says whose times they are.
2. **Reminders on the minute**, from cached timetables. Each reminder is posted exactly once (see "Reminders at scale").
3. **Per-person places across time zones**, plus channel reminders with their own place.
4. **The Quran**, as its own app (GlobalQuran): 100+ translations in about 70 languages, ◀ ▶ reading and a daily verse. No listed Slack app has it.
5. **Ramadan done by the MuslimSalat rules.** Suhoor gets a reminder, never an adhan. Iftar is the Maghrib message
   relabelled, never a second message. It follows the Hijri date and a ±2 day moon-sighting adjustment.
6. **Free and open source**, with no premium tier, and run on MuslimSalat's own servers.

### Slack Marketplace requirements (checked 11 December 2026)

| Requirement | How this app meets it |
|---|---|
| **10 active workspaces** (used in the last 28 days, sandboxes don't count) before submitting, and kept for the whole review (from July 2026, [changelog](https://docs.slack.dev/changelog/2026/09/01/slack-marketplace-install-requirement)) | **Not met yet.** The app is new; the listing is ready to submit once 10 workspaces use it. |
| Fewest scopes, each justified; no `*:history` | `commands` (slash commands), `chat:write` (reminders in its DM with each person and in channels it was added to), `users:read` (time zone and locale as hints). No history, no email, no `im:write`, no `chat:write.public`. |
| OAuth v2 with `state`, and a direct install URL that answers 302 to `slack.com/oauth/v2/authorize` | `/slack/install` sets a signed, 10-minute state in an HttpOnly cookie and redirects. `/slack/oauth_redirect` checks the state and cookie before exchanging the code. |
| Request signing | Every request is checked: `v0` HMAC-SHA256 of the body with the signing secret, timestamps older than 5 minutes refused, constant-time compare. |
| Store tokens securely, never log them | Bot tokens are encrypted with AES-256-GCM (the workspace ID as additional data), and the key is outside the database. Tokens are never logged. |
| Uninstall | `app_uninstalled` and `tokens_revoked`, in either order, delete everything for the workspace. A revoked token met while posting does the same. |
| Landing page with install and a post-install confirmation with next steps | [slack.muslimsalat.com](https://slack.muslimsalat.com) and `/slack/oauth_redirect` ("Open in Slack" and next steps). The installer also gets a welcome DM. |
| Privacy policy: what is collected, retention, access and deletion, a contact | [slack.muslimsalat.com/privacy](https://slack.muslimsalat.com/privacy) |
| Support page with email, no account, a reply within 2 business days | [slack.muslimsalat.com/support](https://slack.muslimsalat.com/support) |
| Only tabs that are used | Home tab, plus a read-only Messages tab for the reminders |
| TLS 1.2+ | Cloudflare in front of Traefik |
| Demo video (install, OAuth, setup, use, uninstall; 30 to 90 s) and 1600×1000 screenshots | Left to record from a real workspace. |
| Reviewers install it themselves; test instructions | No outside account is needed; the steps are in "Listing text" below. |
| Review time | Preliminary review up to 10 business days. Functional review up to 10 weeks for a new app. Settings are locked after approval. |

Token rotation is optional. It was left off: once on, it cannot be turned off, and it adds a refresh every 12 hours for no
gain here.

## How it works

```
Slack ──HTTPS──▶ slack.muslimsalat.com  (MuslimSalat)  ┐ one container; the Host header picks the app,
             └─▶ slack.globalquran.com  (GlobalQuran)  ┘ each with its own credentials, database and pages
                                        ┌─ /slack/commands      slash commands (3 s, else response_url)
                                        ├─ /slack/interactions  buttons, menus, modals, Home tab
                                        ├─ /slack/events        app_home_opened, app_uninstalled, tokens_revoked
                                        └─ /slack/install, /slack/oauth_redirect   OAuth v2
handlers ──▶ cache ──▶ muslimsalat.com (v5 API)      scheduler (one container at a time) ──▶ plan from cached timetables
         └─▶ api.globalquran.com                       ──▶ one queue per workspace ──▶ chat.postMessage
```

- **Prayer times** follow `apps/SPEC.md` section 2:
  - `/{place}/monthly.json?date=YYYY-MM-01&ramadan=1` is fetched with the app's own key in `X-API-Key`.
  - `method` and `asr` are sent **only** when someone chose them. A place someone types always gets its local mosque.
  - Every answer shows `prayer_method_name`.
  - Times are wall-clock times in the place's `timezone_name`, turned into instants with the zone database, so DST is
    right everywhere.
- **Quran** comes from the Global Quran API endpoints the Discord bot and the MCP servers use: `/v1/quran` (editions),
  `/v1/surah`, `/v1/ayah/{ref}/{editions}` and `/v1/surah/{n}/{editions}`. Lists are cached for a day and text for a week.
- The code is the Discord bot's, copied and adapted:
  - Copied: `internal/prayer` (API client and cache), `internal/quran`, `internal/i18n` (muslimsalat.com's 39 languages)
    and `internal/fake`.
  - Adapted from the Discord bot: `internal/schedule` (people and channels in many workspaces, per-workspace queues,
    429 handling, pause) and `internal/store`.
  - New: `internal/slack` (Web API, signing, Block Kit, no dependencies) and `internal/app` (handlers, Home tab, modals,
    pages, reminder messages).

### Reminders at scale

- **One fetch per timetable.** A month of times is fetched once per distinct timetable: a place, plus a method and Asr
  only if chosen. It is kept in memory and in SQLite, refreshed weekly, and shared by every person and channel in that
  city in every workspace. `TestManyWorkspacesShareTimetables` plans 20,000 subscriptions in 400 workspaces with 5 API
  calls. If the API is down, the stored month is used.
- **No per-person or per-minute API calls.** The scheduler plans every event of the next 26 hours, sorted by time, and
  sleeps until the next one. It plans again every hour, at once after a settings change in the same process, and within
  10 seconds after one in another.
- **Exactly once.** Every event has a stable ID (`team:target:date:prayer`), recorded in SQLite **before** it is posted.
  A restart, a replan, or the old and new containers overlapping during a deploy cannot post a reminder twice.
  `TestRunnerPostsEachEventOnce` runs two schedulers against one database for 36 simulated hours, with 2,100 people and
  channels in 50 workspaces across a DST change.
- **No stale reminders.** A reminder more than 10 minutes late, because the app was down, is skipped rather than posted.
- **Cleanup.** An archived or deleted channel, removing the app from a channel, or a deactivated account stops that
  target. A revoked token forgets the whole workspace.
- **One poster at a time.** Only the process holding `DATA_DIR/leader.lock` posts reminders. During a deploy the new
  container answers Slack at once and takes over reminders when the old one exits.
- **Tests** cover London's spring and autumn changes, the non-existent and repeated hours, New York, Sydney, Karachi,
  Auckland and Honolulu, the day and month change, Friday, Ramadan with a moon-sighting adjustment, the pause, the daily
  verse across DST, 429 retries, gone channels and revoked workspaces.

### What it stores

Each app has its own SQLite database in `DATA_DIR`: `app.db` (MuslimSalat, also the timetable cache) and `quran.db`
(GlobalQuran). An install of one app knows nothing of the other.

- Each workspace's install, with its token encrypted.
- Each person's place and choices, and their Slack time zone and locale as hints.
- Channel reminders and daily verses.
- Cached timetables, by place.
- A 72-hour record of posted reminders.

It keeps no messages and no member lists, and it reads no history. See [the privacy policy](https://slack.muslimsalat.com/privacy).

## Tested in Slack (11 and 12 December 2026)

Both apps were installed with their own Add to Slack links in a real workspace and used there:

- **MuslimSalat**: every command; the Home tab (place form, reminders on, prayers, notice, test reminder); the welcome
  message; `/salat channel` in a private channel, including the "add me first" answer before the app was invited.
  Real reminders arrived on the minute: a 20-minute notice and Fajr by DM (Mumbai, 23:54 and 00:14 UTC), and Fajr in
  the channel (Karachi, 00:46 UTC).
- **GlobalQuran**: `/quran` passages in English and French, ◀ ▶, `help`, `translations`, `daily` in a channel and by DM;
  the Home tab (daily verse on, hour, translation menu, channel list); Post in channel; the daily verse in the channel
  and by DM at 01:00 London time.
- Found and fixed on the way: an English translation set right to left after the Arabic, the share button lost when
  paging, and Post in channel, which now posts as the app (Slack ignores an in_channel response to a private answer).

## Run it

| Variable | |
|---|---|
| `SLACK_CLIENT_ID`, `SLACK_CLIENT_SECRET`, `SLACK_SIGNING_SECRET`, `SLACK_APP_ID` | The MuslimSalat app, from api.slack.com › Basic Information |
| `QURAN_SLACK_CLIENT_ID`, `QURAN_SLACK_CLIENT_SECRET`, `QURAN_SLACK_SIGNING_SECRET`, `QURAN_SLACK_APP_ID` | The GlobalQuran app |
| `TOKEN_KEY` | 32 random bytes as hex (`openssl rand -hex 32`). Encrypts the workspaces' tokens; never change it. |
| `MUSLIMSALAT_API_KEY` | The app's MuslimSalat key (`ms_slack_…`), from migration `000049_muslimsalat_slack_keys` |
| `GLOBALQURAN_API_KEY` | The app's Global Quran key (`gq_slack_…`), from the same migration |
| `BASE_URL`, `QURAN_BASE_URL` | Default `https://slack.muslimsalat.com` and `https://slack.globalquran.com`; requests to any other host go to MuslimSalat |
| `DATA_DIR` | Where the SQLite database and lock live (default `/data`) |
| `PORT` | HTTP port (default 8080) |
| `SUPPORT_EMAIL` | Shown on the pages (default info@globalquran.com) |
| `REMINDERS` | `0` serves requests only (the deploy's trial container) |

```bash
go test -race ./...                              # unit tests, with fakes for both APIs and for Slack
go test -tags live -run Live -v ./internal/app/  # the commands against the real APIs (no Slack needed)
```

Each Slack app is created from its manifest at api.slack.com › Create New App › From an app manifest:
[`slack/manifest.yml`](slack/manifest.yml) (MuslimSalat, icon `slack/muslimsalat-icon.png`) and
[`slack/globalquran-manifest.yml`](slack/globalquran-manifest.yml) (GlobalQuran, icon `slack/globalquran-icon.png`).

## Deploy

It deploys like the MCP server and the Discord bot: the same server, the same `globalquran` Docker network, and its own
Traefik router for both hosts. DNS is the proxied `slack` A record of each domain in microservices
`terraform/settings-dns.tf`.

- **Dockerfile**: a multi-stage build, Alpine with `tzdata`, a non-root user, `/data` as a volume, and a health check.
- **`deploy/deploy.sh IMAGE`**:
  1. Checks the keys' prefixes and `TOKEN_KEY`.
  2. Starts a trial container that serves requests only, and waits for its health check.
  3. Starts the new container on `slack.muslimsalat.com` and `slack.globalquran.com` with the `muslimsalat-slack-data` volume.
  4. Stops the old container once the new one is healthy.
  5. Confirms the new container has taken over the reminders.

  The secrets live in `/root/.config/muslimsalat-slack.env` on the server:

  ```bash
  set -a; . /root/.config/muslimsalat-slack.env; set +a
  docker build -t muslimsalat-slack:<sha> https://github.com/MuslimSalat/muslimsalat-slack.git#<sha>
  bash deploy.sh muslimsalat-slack:<sha>
  ```

  `deploy.sh - off` removes the containers and keeps the data volume.
- **CI**:
  - `.github/workflows/ci.yml` runs gofmt, vet and `go test -race`, then pushes `ghcr.io/muslimsalat/muslimsalat-slack`
    on `main`.
  - `.github/workflows/deploy.yml` deploys by hand over SSH. The secrets go over SSH's standard input, never on a
    command line.

## Listing text (Slack Marketplace)

### Where the two Marketplace listings stand (12 December 2026)

Both apps have public distribution on, and the Slack Marketplace Agreement is accepted. In api.slack.com › Submit to
Slack Marketplace, for each app:

1. **App listing**: done. Name, icon, short and long description, categories (HR & Team Culture, Health & Wellness),
   landing, privacy and support URLs, support email, English (U.S. and U.K.), Free, and the images in
   [`slack/screenshots/`](slack/screenshots/) (real Slack screens in a 1600×1000 frame). No video.
2. **Scopes**: done, with a reason for each scope; the install URL matches.
3. **Security and compliance**: done. Developer MuslimSalat.com / GlobalQuran.com, headquarters United Kingdom,
   data in Vultr's Los Angeles data center (United States) behind Cloudflare, retention and deletion as in the privacy
   policy, sub-processors Vultr and Cloudflare, no LLM, not HIPAA, no SSO/SAML, no dedicated security team, no
   disclosure or bounty program, security contact info@globalquran.com.
4. **Testing information**: done. Contact Basit, info@globalquran.com and the owner's phone; no account needed;
   walkthrough at [`slack/review/`](slack/review/); updates go to the private channel #salat-quran-test.
5. **Automated checks**: three blockers for each app, then **Submit App for Review**:
   - fewer than **10 active workspaces** (the count can take 24 hours to update);
   - fewer than **20 monthly active users** (can take 3 days to update);
   - **TLS 1.2+ not verified** for every URL. The cause is Cloudflare, not the server: in the shared Terraform
     (`git-private-apps/microservices/terraform/settings.tf`, `zone_settings`) both zones have
     `min_tls_version = "1.0"`. Slack wants TLS 1.0 and 1.1 refused. Raising it to `"1.2"` is zone-wide (every
     globalquran.com and muslimsalat.com host, the API included) and cuts off only very old clients (before
     Android 4.4, IE 10, old curl/OpenSSL). Per-hostname TLS needs Cloudflare's paid Advanced Certificate Manager,
     and the origin accepts only Cloudflare, so leaving the Slack hosts unproxied isn't an option.

### MuslimSalat

**Name:** MuslimSalat · **Short description** (10 words or fewer): *Prayer times from your local mosque, with prayer reminders.*

**Categories:** Lifestyle, Productivity (HR & Team Culture) · **Pricing:** Free

**Long description:** as in `display_information.long_description` of the manifest.

**Test instructions for reviewers:**

1. Install with the Add to Slack button; no outside account is needed.
2. Open MuslimSalat › Home and click **Set your place** (try London, which follows Regent's Park Mosque).
3. Click **Turn on reminders**, then **Send me a test reminder**. A sample arrives in the app's Messages tab, and real
   ones arrive at each prayer time.
4. Try `/prayertimes Istanbul tomorrow`, `/nextprayer`, `/qibla`, `/ramadan` and `/hijri`, and **Post in channel**.
5. In a channel, `/invite @MuslimSalat`, then `/salat channel` and save; then `/salat channel off`.
6. Uninstall: everything for the workspace is deleted at once.

**Scopes, and why:**

- `commands`: the six slash commands.
- `chat:write`: post the reminders in the app's DM with each person who turned them on, and in channels it was added to.
- `users:read`: read the person's time zone and locale, only to suggest their city and language.

### GlobalQuran

**Name:** GlobalQuran · **Short description** (10 words or fewer): *The Quran with 100+ translations and a daily verse.*

**Categories:** Lifestyle, Productivity (HR & Team Culture) · **Pricing:** Free

**Long description:** as in `display_information.long_description` of `slack/globalquran-manifest.yml`.

**Test instructions for reviewers:**

1. Install with the Add to Slack button; no outside account is needed.
2. Type `/quran 2:255`; click ▶ to read on, then **Post in channel**.
3. Open GlobalQuran › Home: choose another translation, then turn on **Daily verse by direct message** and pick an hour.
4. Try `/quran 36`, `/quran`, `/quran 1:1 fr.hamidullah`, `/quran translations` and `/quran help`.
5. In a channel, `/invite @GlobalQuran`, then `/quran daily 7`; then `/quran daily off`.
6. Uninstall: everything for the workspace is deleted at once.

**Scopes, and why:**

- `commands`: the `/quran` command.
- `chat:write`: post the daily verse in the app's DM with each person who turned it on, and in channels it was added to.
- `users:read`: read the person's time zone and locale, only to pick their translation and the hour of their daily verse.

## License

Apache 2.0 ([LICENSE](LICENSE)). The "MuslimSalat" and "Global Quran" names and logos are not part of that license.
Quran text and translations are served by Global Quran under their own terms.
