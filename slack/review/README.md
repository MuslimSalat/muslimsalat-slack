# Walkthrough for Slack Marketplace reviewers

Screenshots of both apps, taken in a real workspace on 11 and 12 December 2026: the install (OAuth) flow, the setup,
and the features. No outside account is needed for either app. The listing images are in [`../screenshots/`](../screenshots/).

## MuslimSalat (prayer times and reminders)

1. **Install.** On [slack.muslimsalat.com](https://slack.muslimsalat.com), click **Add to Slack**.

   ![Landing page](muslimsalat-1-landing.png)

2. **OAuth.** Slack asks for three scopes: `commands`, `chat:write`, `users:read`. Click **Allow**.

   ![OAuth consent](muslimsalat-2-allow.jpg)

3. **Welcome.** The installer gets a welcome message in the app's Messages tab, with **Set my place**.

   ![Welcome message](muslimsalat-3-welcome.jpg)

4. **Setup.** The place form is filled in with the city of the person's Slack time zone. Save it.

   ![Place form](muslimsalat-4-place.jpg)

5. **Reminders.** In the Home tab, **Turn on reminders**. Then use **Send me a test reminder**.

   ![Reminders on](muslimsalat-5-reminders-on.jpg)

6. **Features:**
   - the Home tab,
   - real reminders: a notice, then the prayer,
   - `/prayertimes Istanbul tomorrow`,
   - `/qibla`,
   - a channel reminder after `/invite @MuslimSalat` and `/salat channel`.

   ![Home tab](../screenshots/muslimsalat-1.png)
   ![Reminders](../screenshots/muslimsalat-2.png)
   ![Prayer times](../screenshots/muslimsalat-3.png)
   ![Qibla](../screenshots/muslimsalat-4.png)
   ![Channel reminder](../screenshots/muslimsalat-5.png)

## GlobalQuran (the Quran)

1. **Install.** On [slack.globalquran.com](https://slack.globalquran.com), click **Add to Slack**.

   ![Landing page](globalquran-1-landing.png)

2. **OAuth.** Slack asks for three scopes: `commands`, `chat:write`, `users:read`. Click **Allow**.

   ![OAuth consent](globalquran-2-allow.jpg)

3. **Welcome.** The installer gets a welcome message with **Send me a verse every day**. The daily verse then arrives at the chosen hour.

   ![Welcome and daily verse](globalquran-3-welcome-and-daily-verse.jpg)

4. **Setup.** In the Home tab, choose a translation and an hour for the daily verse.

   ![Daily verse on](globalquran-4-daily-verse-on.jpg)

5. **Features:**
   - the Home tab,
   - `/quran 112` with ◀ ▶, posted in a channel with **Post in channel**,
   - the daily verse by DM,
   - the daily verse in a channel after `/invite @GlobalQuran` and `/quran daily 7`.

   ![Home tab](../screenshots/globalquran-1.png)
   ![Passage shared in a channel](../screenshots/globalquran-2.png)
   ![Daily verse by DM](../screenshots/globalquran-3.png)
   ![Daily verse in a channel](../screenshots/globalquran-4.png)

**Uninstall:** removing either app deletes everything stored for the workspace at once.
