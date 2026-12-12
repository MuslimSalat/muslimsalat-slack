// Package store keeps each workspace's install (its bot token, encrypted), each person's own place and reminder
// choices, channel reminders, daily verses, cached timetables and the record of what was posted, in one SQLite
// file (WAL mode, safe for the two containers that run side by side for a few seconds during a deploy).
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Prayer bits for Prefs.Prayers.
const (
	BitFajr uint8 = 1 << iota
	BitSunrise
	BitDhuhr
	BitAsr
	BitMaghrib
	BitIsha
)

// DefaultPrayers is the five prayers; sunrise is off by default and never has an adhan (apps/SPEC.md section 3).
const DefaultPrayers = BitFajr | BitDhuhr | BitAsr | BitMaghrib | BitIsha

// PrayerBit maps a prayer name to its bit.
func PrayerBit(name string) uint8 {
	switch name {
	case "fajr":
		return BitFajr
	case "sunrise":
		return BitSunrise
	case "dhuhr":
		return BitDhuhr
	case "asr":
		return BitAsr
	case "maghrib":
		return BitMaghrib
	case "isha":
		return BitIsha
	}
	return 0
}

// Prefs is what a person (or a channel) chose. Method and Asr stay empty unless chosen: empty means the local
// mosque's timetable (apps/SPEC.md section 2), so nothing is ever filled in from a default.
type Prefs struct {
	Place       string
	Method      string
	Asr         string
	Prayers     uint8
	PreMinutes  int  // a gentle notice this many minutes before each prayer; 0: off
	Ramadan     bool // Suhoor reminder, and Maghrib marked Iftar, in Ramadan
	Suhoor      int  // minutes before Imsak; 0: no Suhoor reminder
	Kahf        bool // Friday reminder to read Surah al-Kahf
	Lang        string
	Clock24     bool
	HijriAdjust int // -2..+2 days, for local moon sighting
	Translation string
}

// DefaultPrefs is what a new subscription starts with.
func DefaultPrefs() Prefs {
	return Prefs{Prayers: DefaultPrayers, Ramadan: true, Suhoor: 30}
}

// Team is one workspace that installed the app.
type Team struct {
	ID          string
	Name        string
	Enterprise  string
	BotUserID   string
	AppID       string
	Token       string // decrypted; sealed in the database
	Scope       string
	InstalledBy string
	InstalledAt time.Time
}

// User is one person in one workspace. Subscribed: reminders come as direct messages from the app.
type User struct {
	TeamID      string
	UserID      string
	Prefs       Prefs
	Subscribed  bool
	SnoozeUntil time.Time // no reminders before this instant ("pause for today")
	TZ          string    // the Slack profile's time zone, a hint for a place
	Locale      string    // the Slack locale, a hint for the language
	HintAt      time.Time // when TZ and Locale were read
}

// Channel posts reminders in one channel for everyone in it.
type Channel struct {
	TeamID    string
	ChannelID string
	Prefs     Prefs
	CreatedBy string
}

// Verse posts one ayah a day at an hour of a place's local time, in a channel or (ChannelID a user ID) in the
// app's DM with a person.
type Verse struct {
	TeamID      string
	ChannelID   string
	Hour        int
	Place       string // whose clock the hour is on: a place, or "tz:Europe/London"; empty: UTC
	Translation string
	Lang        string
}

// Sub is one target the scheduler posts to: a person's DM or a channel.
type Sub struct {
	TeamID      string
	Target      string // user ID (posted to the app's DM with them) or channel ID
	IsUser      bool
	Prefs       Prefs
	SnoozeUntil time.Time
}

type Store struct {
	db   *sql.DB
	seal *Sealer
}

const schema = `
CREATE TABLE IF NOT EXISTS teams (
  team_id TEXT PRIMARY KEY, name TEXT NOT NULL DEFAULT '', enterprise_id TEXT NOT NULL DEFAULT '', bot_user_id TEXT NOT NULL DEFAULT '',
  app_id TEXT NOT NULL DEFAULT '', bot_token TEXT NOT NULL, scope TEXT NOT NULL DEFAULT '', installed_by TEXT NOT NULL DEFAULT '',
  installed_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS users (
  team_id TEXT NOT NULL, user_id TEXT NOT NULL,
  place TEXT NOT NULL DEFAULT '', method TEXT NOT NULL DEFAULT '', asr TEXT NOT NULL DEFAULT '',
  prayers INTEGER NOT NULL DEFAULT 61, pre_minutes INTEGER NOT NULL DEFAULT 0, ramadan INTEGER NOT NULL DEFAULT 1,
  suhoor INTEGER NOT NULL DEFAULT 30, kahf INTEGER NOT NULL DEFAULT 0, lang TEXT NOT NULL DEFAULT '', clock24 INTEGER NOT NULL DEFAULT 0,
  hijri_adjust INTEGER NOT NULL DEFAULT 0, translation TEXT NOT NULL DEFAULT '',
  subscribed INTEGER NOT NULL DEFAULT 0, snooze_until INTEGER NOT NULL DEFAULT 0,
  tz TEXT NOT NULL DEFAULT '', locale TEXT NOT NULL DEFAULT '', hint_at INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (team_id, user_id));
CREATE TABLE IF NOT EXISTS channels (
  team_id TEXT NOT NULL, channel_id TEXT NOT NULL,
  place TEXT NOT NULL DEFAULT '', method TEXT NOT NULL DEFAULT '', asr TEXT NOT NULL DEFAULT '',
  prayers INTEGER NOT NULL DEFAULT 61, pre_minutes INTEGER NOT NULL DEFAULT 0, ramadan INTEGER NOT NULL DEFAULT 1,
  suhoor INTEGER NOT NULL DEFAULT 30, kahf INTEGER NOT NULL DEFAULT 0, lang TEXT NOT NULL DEFAULT '', clock24 INTEGER NOT NULL DEFAULT 0,
  hijri_adjust INTEGER NOT NULL DEFAULT 0, translation TEXT NOT NULL DEFAULT '', created_by TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (team_id, channel_id));
CREATE TABLE IF NOT EXISTS verses (
  team_id TEXT NOT NULL, channel_id TEXT NOT NULL, hour INTEGER NOT NULL, place TEXT NOT NULL DEFAULT '',
  translation TEXT NOT NULL DEFAULT '', lang TEXT NOT NULL DEFAULT '', PRIMARY KEY (team_id, channel_id));
CREATE TABLE IF NOT EXISTS months (key TEXT NOT NULL, month TEXT NOT NULL, body BLOB NOT NULL, fetched_at INTEGER NOT NULL,
  PRIMARY KEY (key, month));
CREATE TABLE IF NOT EXISTS sent (id TEXT PRIMARY KEY, at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS sent_at ON sent (at);
CREATE TABLE IF NOT EXISTS meta (k TEXT PRIMARY KEY, v INTEGER NOT NULL);
INSERT OR IGNORE INTO meta (k, v) VALUES ('config_version', 0);
`

// Open opens (and creates) the database. path ":memory:" is for tests. The sealer encrypts tokens.
func Open(path string, seal *Sealer) (*Store, error) {
	if seal == nil {
		return nil, errors.New("a token sealer is required")
	}
	dsn := path
	if path != ":memory:" {
		dsn = "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(10000)&_pragma=synchronous(NORMAL)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if path == ":memory:" {
		db.SetMaxOpenConns(1) // one connection, or each would get its own empty database
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("database schema: %w", err)
	}
	return &Store{db: db, seal: seal}, nil
}

func (s *Store) Close() error { return s.db.Close() }
func (s *Store) Ping() error  { return s.db.Ping() }

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func unix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func fromUnix(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

// write runs f in a transaction and marks that settings changed, so every running scheduler plans again.
func (s *Store) write(f func(tx *sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := f(tx); err != nil {
		tx.Rollback()
		return err
	}
	if _, err := tx.Exec(`UPDATE meta SET v = v + 1 WHERE k = 'config_version'`); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// ConfigVersion changes whenever any settings change.
func (s *Store) ConfigVersion() (int64, error) {
	var v int64
	err := s.db.QueryRow(`SELECT v FROM meta WHERE k = 'config_version'`).Scan(&v)
	return v, err
}

// ---------- teams ----------

// SaveTeam stores (or replaces) an install. The token is encrypted before it is written.
func (s *Store) SaveTeam(t Team) error {
	sealed, err := s.seal.Seal(t.ID, t.Token)
	if err != nil {
		return err
	}
	if t.InstalledAt.IsZero() {
		t.InstalledAt = time.Now()
	}
	return s.write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT OR REPLACE INTO teams (team_id, name, enterprise_id, bot_user_id, app_id, bot_token, scope, installed_by, installed_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, t.ID, t.Name, t.Enterprise, t.BotUserID, t.AppID, sealed, t.Scope, t.InstalledBy, t.InstalledAt.Unix())
		return err
	})
}

// Team returns an install with its token decrypted; ok is false when the workspace has not installed the app.
func (s *Store) Team(id string) (Team, bool, error) {
	var t Team
	var sealed string
	var at int64
	err := s.db.QueryRow(`SELECT team_id, name, enterprise_id, bot_user_id, app_id, bot_token, scope, installed_by, installed_at FROM teams WHERE team_id = ?`, id).
		Scan(&t.ID, &t.Name, &t.Enterprise, &t.BotUserID, &t.AppID, &sealed, &t.Scope, &t.InstalledBy, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return Team{}, false, nil
	}
	if err != nil {
		return Team{}, false, err
	}
	t.InstalledAt = fromUnix(at)
	if t.Token, err = s.seal.Open(t.ID, sealed); err != nil {
		return Team{}, false, err
	}
	return t, true, nil
}

// DeleteTeam forgets everything about a workspace: its token, its people's settings, its channels and verses.
// Called when the app is uninstalled or its tokens are revoked.
func (s *Store) DeleteTeam(id string) error {
	return s.write(func(tx *sql.Tx) error {
		for _, t := range []string{"teams", "users", "channels", "verses"} {
			if _, err := tx.Exec(`DELETE FROM `+t+` WHERE team_id = ?`, id); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`DELETE FROM sent WHERE id LIKE ?`, id+":%")
		return err
	})
}

// ---------- prefs columns, shared by users and channels ----------

const prefCols = `place, method, asr, prayers, pre_minutes, ramadan, suhoor, kahf, lang, clock24, hijri_adjust, translation`

func prefArgs(p Prefs) []any {
	return []any{p.Place, p.Method, p.Asr, int(p.Prayers), p.PreMinutes, b2i(p.Ramadan), p.Suhoor, b2i(p.Kahf), p.Lang, b2i(p.Clock24), p.HijriAdjust, p.Translation}
}

type prefScan struct {
	p                     *Prefs
	prayers, ram, kahf, c int
}

func (ps *prefScan) dest() []any {
	p := ps.p
	return []any{&p.Place, &p.Method, &p.Asr, &ps.prayers, &p.PreMinutes, &ps.ram, &p.Suhoor, &ps.kahf, &p.Lang, &ps.c, &p.HijriAdjust, &p.Translation}
}

func (ps *prefScan) done() {
	ps.p.Prayers, ps.p.Ramadan, ps.p.Kahf, ps.p.Clock24 = uint8(ps.prayers), ps.ram == 1, ps.kahf == 1, ps.c == 1
}

// ---------- users ----------

const userCols = `team_id, user_id, ` + prefCols + `, subscribed, snooze_until, tz, locale, hint_at`

func scanUser(sc interface{ Scan(...any) error }) (User, error) {
	var u User
	ps := prefScan{p: &u.Prefs}
	var sub int
	var snooze, hint int64
	dest := append([]any{&u.TeamID, &u.UserID}, ps.dest()...)
	dest = append(dest, &sub, &snooze, &u.TZ, &u.Locale, &hint)
	err := sc.Scan(dest...)
	ps.done()
	u.Subscribed, u.SnoozeUntil, u.HintAt = sub == 1, fromUnix(snooze), fromUnix(hint)
	return u, err
}

// User returns a person's settings; someone never seen gets the default prefs, not subscribed.
func (s *Store) User(teamID, userID string) (User, error) {
	u, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE team_id = ? AND user_id = ?`, teamID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return User{TeamID: teamID, UserID: userID, Prefs: DefaultPrefs()}, nil
	}
	return u, err
}

// SaveUser stores a person's settings.
func (s *Store) SaveUser(u User) error {
	return s.write(func(tx *sql.Tx) error {
		args := append([]any{u.TeamID, u.UserID}, prefArgs(u.Prefs)...)
		args = append(args, b2i(u.Subscribed), unix(u.SnoozeUntil), u.TZ, u.Locale, unix(u.HintAt))
		_, err := tx.Exec(`INSERT OR REPLACE INTO users (`+userCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, args...)
		return err
	})
}

// SaveHint keeps a person's Slack time zone and locale. It does not touch their settings or wake the scheduler.
func (s *Store) SaveHint(teamID, userID, tz, locale string, at time.Time) error {
	_, err := s.db.Exec(`INSERT INTO users (team_id, user_id, tz, locale, hint_at) VALUES (?, ?, ?, ?, ?)
ON CONFLICT (team_id, user_id) DO UPDATE SET tz = excluded.tz, locale = excluded.locale, hint_at = excluded.hint_at`,
		teamID, userID, tz, locale, unix(at))
	return err
}

// DeleteUser forgets a person (they asked, or their account was deactivated).
func (s *Store) DeleteUser(teamID, userID string) error {
	return s.write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM users WHERE team_id = ? AND user_id = ?`, teamID, userID)
		return err
	})
}

// ---------- channels ----------

const channelCols = `team_id, channel_id, ` + prefCols + `, created_by`

func scanChannel(sc interface{ Scan(...any) error }) (Channel, error) {
	var c Channel
	ps := prefScan{p: &c.Prefs}
	dest := append([]any{&c.TeamID, &c.ChannelID}, ps.dest()...)
	dest = append(dest, &c.CreatedBy)
	err := sc.Scan(dest...)
	ps.done()
	return c, err
}

func (s *Store) SaveChannel(c Channel) error {
	return s.write(func(tx *sql.Tx) error {
		args := append([]any{c.TeamID, c.ChannelID}, prefArgs(c.Prefs)...)
		args = append(args, c.CreatedBy)
		_, err := tx.Exec(`INSERT OR REPLACE INTO channels (`+channelCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, args...)
		return err
	})
}

func (s *Store) Channel(teamID, channelID string) (Channel, bool, error) {
	c, err := scanChannel(s.db.QueryRow(`SELECT `+channelCols+` FROM channels WHERE team_id = ? AND channel_id = ?`, teamID, channelID))
	if errors.Is(err, sql.ErrNoRows) {
		return Channel{}, false, nil
	}
	return c, err == nil, err
}

// Channels returns one workspace's channel reminders.
func (s *Store) Channels(teamID string) ([]Channel, error) {
	rows, err := s.db.Query(`SELECT `+channelCols+` FROM channels WHERE team_id = ? ORDER BY channel_id`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Channel
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) DeleteChannel(teamID, channelID string) (bool, error) {
	var n int64
	err := s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM channels WHERE team_id = ? AND channel_id = ?`, teamID, channelID)
		if err == nil {
			n, _ = res.RowsAffected()
		}
		return err
	})
	return n > 0, err
}

// DeleteTarget stops everything posted to a channel or person the app can no longer reach.
func (s *Store) DeleteTarget(teamID, target string) error {
	return s.write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM channels WHERE team_id = ? AND channel_id = ?`, teamID, target); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM verses WHERE team_id = ? AND channel_id = ?`, teamID, target); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE users SET subscribed = 0 WHERE team_id = ? AND user_id = ?`, teamID, target)
		return err
	})
}

// ---------- daily verse ----------

func (s *Store) SaveVerse(v Verse) error {
	return s.write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT OR REPLACE INTO verses (team_id, channel_id, hour, place, translation, lang) VALUES (?, ?, ?, ?, ?, ?)`,
			v.TeamID, v.ChannelID, v.Hour, v.Place, v.Translation, v.Lang)
		return err
	})
}

func (s *Store) DeleteVerse(teamID, channelID string) (bool, error) {
	var n int64
	err := s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM verses WHERE team_id = ? AND channel_id = ?`, teamID, channelID)
		if err == nil {
			n, _ = res.RowsAffected()
		}
		return err
	})
	return n > 0, err
}

// Verses returns one workspace's daily verses, or every workspace's with teamID "".
func (s *Store) Verses(teamID string) ([]Verse, error) {
	q, args := `SELECT team_id, channel_id, hour, place, translation, lang FROM verses`, []any{}
	if teamID != "" {
		q += ` WHERE team_id = ?`
		args = append(args, teamID)
	}
	rows, err := s.db.Query(q+` ORDER BY team_id, channel_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Verse
	for rows.Next() {
		var v Verse
		if err := rows.Scan(&v.TeamID, &v.ChannelID, &v.Hour, &v.Place, &v.Translation, &v.Lang); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ---------- what the scheduler reads ----------

// Subs returns every subscribed person and every channel reminder that has a place, across all workspaces.
func (s *Store) Subs() ([]Sub, error) {
	var out []Sub
	rows, err := s.db.Query(`SELECT ` + userCols + ` FROM users WHERE subscribed = 1 AND place != '' AND team_id IN (SELECT team_id FROM teams) ORDER BY team_id, user_id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, Sub{TeamID: u.TeamID, Target: u.UserID, IsUser: true, Prefs: u.Prefs, SnoozeUntil: u.SnoozeUntil})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = s.db.Query(`SELECT ` + channelCols + ` FROM channels WHERE place != '' AND team_id IN (SELECT team_id FROM teams) ORDER BY team_id, channel_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, Sub{TeamID: c.TeamID, Target: c.ChannelID, Prefs: c.Prefs})
	}
	return out, rows.Err()
}

// ---------- timetable cache (prayer.MonthStore) ----------

func (s *Store) LoadMonth(key, month string) ([]byte, time.Time, bool) {
	var body []byte
	var at int64
	if err := s.db.QueryRow(`SELECT body, fetched_at FROM months WHERE key = ? AND month = ?`, key, month).Scan(&body, &at); err != nil {
		return nil, time.Time{}, false
	}
	return body, time.Unix(at, 0), true
}

func (s *Store) SaveMonth(key, month string, body []byte, fetched time.Time) error {
	_, err := s.db.Exec(`INSERT OR REPLACE INTO months (key, month, body, fetched_at) VALUES (?, ?, ?, ?)`, key, month, body, fetched.Unix())
	return err
}

// PruneMonths drops cached months before the given one ("2026-11").
func (s *Store) PruneMonths(before string) error {
	_, err := s.db.Exec(`DELETE FROM months WHERE month < ?`, before)
	return err
}

// ---------- what was posted ----------

// MarkSent records an event as posted. It returns false when it was already recorded, by this process or by
// another one sharing the database, so nothing is posted twice.
func (s *Store) MarkSent(id string, at time.Time) (bool, error) {
	res, err := s.db.Exec(`INSERT OR IGNORE INTO sent (id, at) VALUES (?, ?)`, id, at.Unix())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// PruneSent forgets events older than t.
func (s *Store) PruneSent(t time.Time) error {
	_, err := s.db.Exec(`DELETE FROM sent WHERE at < ?`, t.Unix())
	return err
}

// Stats counts what is set up, for the health page and logs.
func (s *Store) Stats() (map[string]int, error) {
	out := map[string]int{}
	for _, q := range []struct{ name, sql string }{
		{"teams", `SELECT COUNT(*) FROM teams`},
		{"subscribers", `SELECT COUNT(*) FROM users WHERE subscribed = 1`},
		{"channels", `SELECT COUNT(*) FROM channels`},
		{"verses", `SELECT COUNT(*) FROM verses`},
		{"months", `SELECT COUNT(*) FROM months`},
	} {
		var n int
		if err := s.db.QueryRow(q.sql).Scan(&n); err != nil {
			return nil, err
		}
		out[strings.TrimSpace(q.name)] = n
	}
	return out, nil
}

// RawToken reads a workspace's token as stored (sealed), to check that it is not kept in clear.
func (s *Store) RawToken(teamID string, out *string) error {
	return s.db.QueryRow(`SELECT bot_token FROM teams WHERE team_id = ?`, teamID).Scan(out)
}
