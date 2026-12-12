package app

// Kind says which of the two Slack apps an App is. One server runs both, each with its own Slack app
// (name, icon, commands, credentials), its own database and its own web pages.
type Kind string

const (
	KindSalat Kind = "salat" // MuslimSalat: prayer times, reminders, Qibla, Ramadan (slack.muslimsalat.com)
	KindQuran Kind = "quran" // GlobalQuran: the Quran, translations, a daily verse (slack.globalquran.com)
)

// Brand is how an app names and shows itself.
type Brand struct {
	Name     string // "MuslimSalat"
	Site     string // "https://muslimsalat.com"
	SiteName string // "muslimsalat.com"
	Icon     string // 192 px, for pages and message footers
	Icon512  string
	Color    string // the page header
	Help     string // the slash command that answers "help"
	Cookie   string // the OAuth state cookie
}

var brands = map[Kind]Brand{
	KindSalat: {Name: "MuslimSalat", Site: SiteURL, SiteName: "muslimsalat.com",
		Icon: "https://muslimsalat.com/static/icon-192.png", Icon512: IconURL, Color: "#173323", Help: "/salat", Cookie: "ms_slack_state"},
	KindQuran: {Name: "GlobalQuran", Site: QuranSite, SiteName: "globalquran.com",
		Icon: "https://globalquran.com/img/icons/icon-192.png", Icon512: "https://globalquran.com/img/icons/icon-512.png",
		Color: "#0f3d3e", Help: "/quran help", Cookie: "gq_slack_state"},
}

// Brand returns the app's name, links and colours.
func (a *App) Brand() Brand {
	if b, ok := brands[a.Kind]; ok {
		return b
	}
	return brands[KindSalat]
}

func (a *App) isQuran() bool { return a.Kind == KindQuran }
