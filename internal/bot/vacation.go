package bot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/happyx-app/HappyX.Bot/internal/api"
	"github.com/happyx-app/HappyX.Bot/internal/i18n"
)

// A member can have several vacations: their own, each in every server they are in or only in
// some, with a note for those servers' admins, and the ones admins set for them in a server.
// /happyx vacation with dates adds one; without dates it lists them, to change or remove one or
// add another in a modal. The survey's 🌴 opens that modal too.

const isoDate = "2006-01-02"

// maxVacationDays is the API's limit, both ends counted; checked here too so the reply is in the
// member's language.
const maxVacationDays = 90

// maxVacationLead is how many days ahead a vacation may start, as in the API.
const maxVacationLead = 365

// maxVacationNote is the longest note, in characters, as in the API.
const maxVacationNote = 80

// whereAll is the value of «In all your servers», in the command's option and in the modal.
const whereAll = "all"

// vacationDraftTTL is how long what someone typed is kept for «Fix», after it couldn't be saved.
const vacationDraftTTL = 30 * time.Minute

var (
	isoDateRe = regexp.MustCompile(`^(\d{4})-(\d{1,2})-(\d{1,2})$`)
	// Day first, as written in every language HappyX speaks but American English: 20/12,
	// 20-12-2026, 20.12.26.
	dayMonthRe = regexp.MustCompile(`^(\d{1,2})[/.\-](\d{1,2})(?:[/.\-](\d{2}|\d{4}))?$`)
)

// parseVacationDate reads a date the way people type it. Without a year it is the one closest
// after notBefore, or a recent one: «20/12» or «2/11» typed on 6 November are this year, «6/1» is
// next January.
func parseVacationDate(s string, notBefore time.Time) (time.Time, bool) {
	s = strings.TrimSuffix(strings.TrimSpace(s), ".") // «20.12.» in German
	var y, m, d int
	if p := isoDateRe.FindStringSubmatch(s); p != nil {
		y, _ = strconv.Atoi(p[1])
		m, _ = strconv.Atoi(p[2])
		d, _ = strconv.Atoi(p[3])
	} else if p := dayMonthRe.FindStringSubmatch(s); p != nil {
		d, _ = strconv.Atoi(p[1])
		m, _ = strconv.Atoi(p[2])
		if p[3] != "" {
			y, _ = strconv.Atoi(p[3])
			if y < 100 {
				y += 2000
			}
		}
	} else {
		return time.Time{}, false
	}
	guess := y == 0
	if guess {
		y = notBefore.Year()
	}
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	if t.Day() != d || int(t.Month()) != m { // 31/2 and the like
		return time.Time{}, false
	}
	// A vacation that started up to maxVacationDays ago may still be on, so those days stay in
	// this year; earlier ones mean next year.
	if guess && t.Before(notBefore.AddDate(0, 0, -maxVacationDays)) {
		t = t.AddDate(1, 0, 0)
	}
	return t, true
}

// guildToday is today's date in the server's timezone.
func guildToday(g api.Guild, now time.Time) time.Time {
	loc, err := time.LoadLocation(g.Timezone)
	if err != nil {
		loc = time.UTC
	}
	y, m, d := now.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// --- How vacations read ---

// dayWithYear is a day with its year, short: «22 dic 2026».
func dayWithYear(l *i18n.Locale, d time.Time) string {
	return l.T("date.with_year", "day", d.Day(), "month", l.List("date.months")[d.Month()-1], "year", d.Year())
}

func parseDays(from, to string) (time.Time, time.Time, bool) {
	f, err1 := time.Parse(isoDate, from)
	t, err2 := time.Parse(isoDate, to)
	return f, t, err1 == nil && err2 == nil
}

// vacationSpan is a vacation's days on their own, as in a list: «1–5 feb 2027», «22 dic 2026 –
// 6 ene 2027», «9 dic 2026».
func vacationSpan(l *i18n.Locale, from, to string) string {
	f, t, ok := parseDays(from, to)
	switch {
	case !ok:
		return from + " – " + to
	case f.Equal(t):
		return dayWithYear(l, f)
	case f.Year() == t.Year() && f.Month() == t.Month():
		return l.T("vacation.span_month", "from_day", f.Day(), "to_day", t.Day(), "month", l.List("date.months")[f.Month()-1], "year", f.Year())
	}
	return l.T("vacation.span", "from", dayWithYear(l, f), "to", dayWithYear(l, t))
}

// vacationDates is a vacation's days inside a sentence: «del 1 al 5 feb 2027».
func vacationDates(l *i18n.Locale, from, to string) string {
	f, t, ok := parseDays(from, to)
	switch {
	case !ok:
		return l.T("vacation.dates", "from", from, "to", to)
	case f.Equal(t):
		return l.T("vacation.dates_one", "date", dayWithYear(l, f))
	case f.Year() == t.Year() && f.Month() == t.Month():
		return l.T("vacation.dates_month", "from_day", f.Day(), "to_day", t.Day(), "month", l.List("date.months")[f.Month()-1], "year", f.Year())
	}
	return l.T("vacation.dates", "from", dayWithYear(l, f), "to", dayWithYear(l, t))
}

// guildNames are the names of v's servers: as Discord markdown (md), bold if asked, or plain, for
// menus and modals, which don't show markdown.
func guildNames(v api.Vacation, md, bold bool) []string {
	names := make([]string, len(v.Guilds))
	for n, g := range v.Guilds {
		names[n] = g.Name
		if md {
			names[n] = escapeMarkdown(g.Name)
		}
		if md && bold {
			names[n] = "**" + names[n] + "**"
		}
	}
	return names
}

// vacationWhere is where a vacation applies, as in a list: «todos tus servidores», «solo
// Equipo Lumen».
func vacationWhere(l *i18n.Locale, v api.Vacation) string { return where(l, v, true) }

// plainWhere is vacationWhere for menus and modals.
func plainWhere(l *i18n.Locale, v api.Vacation) string { return where(l, v, false) }

func where(l *i18n.Locale, v api.Vacation, md bool) string {
	if v.Everywhere {
		return l.T("vacation.where_all")
	}
	return l.T("vacation.where_some", "servers", joinAnd(l, guildNames(v, md, false)))
}

// vacationIn is where a vacation applies, inside a sentence: «en todos tus servidores», «en
// **Equipo Lumen**».
func vacationIn(l *i18n.Locale, v api.Vacation) string {
	if v.Everywhere {
		return l.T("vacation.in_all")
	}
	return l.T("vacation.in_some", "servers", joinAnd(l, guildNames(v, true, true)))
}

// plainIn is vacationIn for modals, which don't show markdown.
func plainIn(l *i18n.Locale, v api.Vacation) string {
	if v.Everywhere {
		return l.T("vacation.in_all")
	}
	return l.T("vacation.in_some", "servers", joinAnd(l, guildNames(v, false, false)))
}

// covers reports whether a already takes every day and server of in: then in adds nothing.
func covers(a api.Vacation, in api.VacationInput) bool {
	if in.From < a.From || a.To < in.To {
		return false
	}
	if a.Everywhere {
		return true
	}
	if in.Everywhere {
		return false
	}
	for _, id := range in.GuildIDs {
		if !slices.ContainsFunc(a.Guilds, func(g api.VacationGuild) bool { return g.DiscordID == id }) {
			return false
		}
	}
	return true
}

// vacationLine is one vacation in the list: its days, where, its note and who set it.
func vacationLine(l *i18n.Locale, v api.Vacation) string {
	parts := []string{"**" + vacationSpan(l, v.From, v.To) + "**", vacationWhere(l, v)}
	if v.Note != "" {
		parts = append(parts, "«"+escapeMarkdown(v.Note)+"»")
	}
	if v.SetByAdmin {
		parts = append(parts, setByText(l, escapeMarkdown(v.SetByName)))
	}
	return strings.Join(parts, " · ")
}

// setByText says which admin set a vacation; name is how it shows, "" if unknown.
func setByText(l *i18n.Locale, name string) string {
	if name == "" {
		return l.T("vacation.set_by_an_admin")
	}
	return l.T("vacation.set_by", "admin", name)
}

// escapeMarkdown shows text people typed as it is, not as Discord formatting or a mention.
func escapeMarkdown(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune("\\*_~`|<>[]()#-:", r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// vacationStatus is what /happyx status says about the member's vacations: the lines to add and
// whether one covers today.
func vacationStatus(l *i18n.Locale, vs []api.Vacation, today time.Time) (lines string, away bool) {
	if len(vs) == 0 {
		return "", false
	}
	day := today.Format(isoDate)
	lines = "\n" + l.T("status.vacations")
	for _, v := range vs {
		lines += "\n" + l.T("status.vacation_line", "dates", vacationSpan(l, v.From, v.To), "where", vacationWhere(l, v))
		if v.From <= day && day <= v.To {
			away = true
		}
	}
	return lines, away
}

// vacationMention is a clickable /happyx vacation, which Discord shows in each user's language.
func (b *Bot) vacationMention() string {
	if id := b.commandID.Load(); id != nil {
		return fmt.Sprintf("</happyx %s:%s>", cmdVacation, *id)
	}
	return "`/happyx " + cmdVacation + "`"
}

// --- Custom IDs ---

const vacPrefix = "hxv"

// The vacation components' actions.
const (
	vacList      = "list"  // button: back to the list
	vacPick      = "pick"  // select: one vacation, to change or remove
	vacAdd       = "add"   // button: open the modal to add one
	vacEdit      = "edit"  // button: open the modal to change ID
	vacDelete    = "del"   // button: remove ID
	vacFix       = "fix"   // button: open the modal again with what couldn't be saved
	vacAddModal  = "addm"  // modal submit: add
	vacEditModal = "editm" // modal submit: change ID
)

// Where a modal was opened from, which its answer updates.
const (
	originList = "l" // the list: it shows the list again
	originText = "t" // any other message: it turns into the confirmation
)

// vacID is the custom ID of the vacation components. The user always comes from the
// interaction, and the API checks the vacation is theirs.
type vacID struct {
	Action string
	ID     int64
	Origin string
}

func (v vacID) String() string {
	return fmt.Sprintf("%s:%s:%d:%s", vacPrefix, v.Action, v.ID, v.Origin)
}

func parseVacID(s string) (vacID, bool) {
	p := strings.Split(s, ":")
	if len(p) != 4 || p[0] != vacPrefix {
		return vacID{}, false
	}
	id, err := strconv.ParseInt(p[2], 10, 64)
	if err != nil || id < 0 {
		return vacID{}, false
	}
	switch p[1] {
	case vacList, vacPick, vacAdd, vacFix, vacAddModal:
	case vacEdit, vacDelete, vacEditModal:
		if id == 0 {
			return vacID{}, false
		}
	default:
		return vacID{}, false
	}
	if p[3] != originList && p[3] != originText {
		return vacID{}, false
	}
	return vacID{Action: p[1], ID: id, Origin: p[3]}, true
}

// --- What someone typed ---

// vacationForm is a vacation as typed, in the command or the modal: the dates as written, where
// (whereAll or server IDs) and the note.
type vacationForm struct {
	From, To string
	Where    []string
	Note     string
}

type vacationDraft struct {
	form   vacationForm
	editID int64
	at     time.Time
}

// draftKey keeps a draft per vacation, so fixing the one a new period clashed with doesn't lose
// the new period.
type draftKey struct {
	user   string
	editID int64
}

func (b *Bot) keepDraft(userID string, f vacationForm, editID int64) {
	now := b.now()
	b.vacationDrafts.Range(func(k, v any) bool {
		if now.Sub(v.(vacationDraft).at) > vacationDraftTTL {
			b.vacationDrafts.Delete(k)
		}
		return true
	})
	b.vacationDrafts.Store(draftKey{userID, editID}, vacationDraft{form: f, editID: editID, at: now})
}

func (b *Bot) draft(userID string, editID int64) (vacationDraft, bool) {
	v, ok := b.vacationDrafts.Load(draftKey{userID, editID})
	if !ok || b.now().Sub(v.(vacationDraft).at) > vacationDraftTTL {
		return vacationDraft{}, false
	}
	return v.(vacationDraft), true
}

// input reads the form against today, or says what is wrong with it.
func (f vacationForm) input(l *i18n.Locale, today time.Time) (api.VacationInput, string) {
	from, ok := parseVacationDate(f.From, today)
	if !ok {
		return api.VacationInput{}, l.T("vacation.bad_date", "date", f.From)
	}
	to, ok := parseVacationDate(f.To, from)
	if !ok {
		return api.VacationInput{}, l.T("vacation.bad_date", "date", f.To)
	}
	if to.Before(from) || to.Before(today) || to.Sub(from) >= maxVacationDays*24*time.Hour || from.After(today.AddDate(0, 0, maxVacationLead)) {
		return api.VacationInput{}, l.T("vacation.invalid", "max", maxVacationDays)
	}
	in := api.VacationInput{From: from.Format(isoDate), To: to.Format(isoDate), Note: strings.TrimSpace(f.Note)}
	if utf8.RuneCountInString(in.Note) > maxVacationNote {
		return api.VacationInput{}, l.T("vacation.note_long", "max", maxVacationNote)
	}
	switch {
	case len(f.Where) == 0 || slices.Equal(f.Where, []string{whereAll}):
		in.Everywhere = true
	case slices.Contains(f.Where, whereAll):
		return api.VacationInput{}, l.T("vacation.where_both")
	default:
		in.GuildIDs = f.Where
	}
	return in, ""
}

// whereOf is where v applies, as the form has it.
func whereOf(v api.Vacation) []string {
	if v.Everywhere {
		return []string{whereAll}
	}
	ids := make([]string, len(v.Guilds))
	for n, g := range v.Guilds {
		ids[n] = g.DiscordID
	}
	return ids
}

// inputDate is a day as the modal shows it to be changed: «22/12/2026».
func inputDate(day string) string {
	t, err := time.Parse(isoDate, day)
	if err != nil {
		return day
	}
	return fmt.Sprintf("%d/%d/%d", t.Day(), t.Month(), t.Year())
}

// started reports whether v's first day is before today: then only its last day and its note
// change.
func started(v api.Vacation, today time.Time) bool {
	return v.From < today.Format(isoDate)
}

// vacationToday is today where the command or button was used: in the server's timezone, or
// UTC in a DM.
func (b *Bot) vacationToday(ctx context.Context, guildID string) time.Time {
	if guildID != "" {
		if g, err := b.api.Guild(ctx, guildID); err == nil {
			return guildToday(g, b.now())
		}
	}
	y, m, d := b.now().UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// --- The command ---

// cmdVacation is /happyx vacation, in a server or in a DM: with dates it adds one; without, it
// lists them.
func (b *Bot) cmdVacation(ctx context.Context, i *discordgo.InteractionCreate, l *i18n.Locale, user *discordgo.User, opts []*discordgo.ApplicationCommandInteractionDataOption) {
	var f vacationForm
	where := ""
	for _, o := range opts {
		switch o.Name {
		case optFrom:
			f.From = o.StringValue()
		case optTo:
			f.To = o.StringValue()
		case optWhere:
			where = strings.TrimSpace(o.StringValue())
		case optNote:
			f.Note = o.StringValue()
		}
	}
	if f.From == "" && f.To == "" {
		data, err := b.vacationList(ctx, l, user, "")
		if err != nil {
			b.replyError(i, l, err)
			return
		}
		b.respond(i, discordgo.InteractionResponseChannelMessageWithSource, data)
		return
	}
	if f.From == "" || f.To == "" {
		b.ephemeral(i, l.T("vacation.both_dates", "command", b.vacationMention()))
		return
	}
	switch {
	case where == "" || where == whereAll:
		f.Where = []string{whereAll}
	default:
		guilds, err := b.api.UserGuilds(ctx, user.ID)
		if err != nil {
			b.replyError(i, l, err)
			return
		}
		if !slices.ContainsFunc(guilds, func(g api.UserGuild) bool { return g.DiscordID == where }) {
			b.ephemeral(i, l.T("vacation.bad_where"))
			return
		}
		f.Where = []string{where}
	}
	b.saveVacation(ctx, i, l, user, f, 0, "")
}

// whereChoices are the suggestions for the command's «where»: every server, this one in a
// server, and each one the member shares with the bot in a DM.
func (b *Bot) whereChoices(ctx context.Context, i *discordgo.InteractionCreate, l *i18n.Locale, typed string) []*discordgo.ApplicationCommandOptionChoice {
	choices := []*discordgo.ApplicationCommandOptionChoice{{Name: l.T("vacation.choice_all"), Value: whereAll}}
	if i.GuildID != "" {
		choices = append(choices, &discordgo.ApplicationCommandOptionChoice{Name: l.T("vacation.choice_here"), Value: i.GuildID})
	} else if guilds, err := b.api.UserGuilds(ctx, interactionUser(i).ID); err == nil {
		for _, g := range guilds {
			choices = append(choices, &discordgo.ApplicationCommandOptionChoice{Name: truncate(l.T("vacation.choice_only", "server", g.Name), 100), Value: g.DiscordID})
		}
	}
	typed = strings.ToLower(strings.TrimSpace(typed))
	choices = slices.DeleteFunc(choices, func(c *discordgo.ApplicationCommandOptionChoice) bool {
		return typed != "" && !strings.Contains(strings.ToLower(c.Name), typed)
	})
	return choices[:min(len(choices), maxPickerServers)]
}

// handleAutocomplete suggests the values of /happyx vacation's «where».
func (b *Bot) handleAutocomplete(ctx context.Context, i *discordgo.InteractionCreate) {
	data := i.ApplicationCommandData()
	if data.Name != "happyx" || len(data.Options) == 0 || data.Options[0].Name != cmdVacation {
		return
	}
	for _, o := range data.Options[0].Options {
		if o.Focused && o.Name == optWhere {
			b.respond(i, discordgo.InteractionApplicationCommandAutocompleteResult, &discordgo.InteractionResponseData{
				Choices: b.whereChoices(ctx, i, b.userLocale(ctx, i), o.StringValue()),
			})
			return
		}
	}
}

// --- Saving ---

// saveVacation adds the vacation typed, or changes editID, and answers: from the command, with a
// new message; from a modal, updating the message it was opened from (origin). What can't be
// saved gets its own message, with a button to fix it.
func (b *Bot) saveVacation(ctx context.Context, i *discordgo.InteractionCreate, l *i18n.Locale, user *discordgo.User, f vacationForm, editID int64, origin string) {
	today := b.vacationToday(ctx, i.GuildID)
	in, problem := f.input(l, today)
	if problem != "" {
		b.keepDraft(user.ID, f, editID)
		b.respond(i, discordgo.InteractionResponseChannelMessageWithSource, vacationProblem(l, problem, nil, origin, editID))
		return
	}
	var v api.Vacation
	var err error
	if editID == 0 {
		v, err = b.api.AddVacation(ctx, user.ID, in)
	} else {
		v, err = b.api.ChangeVacation(ctx, user.ID, editID, in)
	}
	var apiErr *api.Error
	switch {
	case errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict && apiErr.Overlaps != nil:
		o := *apiErr.Overlaps
		args := []any{"dates", vacationDates(l, o.From, o.To), "where", vacationWhere(l, o)}
		if editID == 0 && covers(o, in) {
			// Those days are already off there: nothing to fix.
			b.ephemeral(i, l.T("vacation.overlaps_inside", args...))
			return
		}
		b.keepDraft(user.ID, f, editID)
		// Only what the form can change: the last day of one that started; the dates when there
		// is a single server.
		key := "vacation.overlaps"
		if in.From < today.Format(isoDate) {
			key = "vacation.overlaps_last"
		} else if guilds, err := b.api.UserGuilds(ctx, user.ID); err == nil && len(guilds) <= 1 {
			key = "vacation.overlaps_dates"
		}
		b.respond(i, discordgo.InteractionResponseChannelMessageWithSource, vacationProblem(l, l.T(key, args...), &o, origin, editID))
		return
	case errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict && apiErr.Max > 0:
		b.ephemeral(i, l.T("vacation.at_max", "max", apiErr.Max))
		return
	case errors.Is(err, api.ErrNotFound) && editID != 0:
		b.ephemeral(i, l.T("vacation.gone"))
		return
	case err != nil:
		b.replyError(i, l, err)
		return
	}
	saved := l.T("vacation.saved", "dates", vacationDates(l, v.From, v.To), "where", vacationIn(l, v))
	// What was typed for this one is done with. A new period that clashed with this one is still
	// to fix: a button goes back to it.
	b.vacationDrafts.Delete(draftKey{user.ID, editID})
	back := []discordgo.MessageComponent{}
	if _, ok := b.draft(user.ID, 0); ok && editID != 0 {
		fixOrigin := originText
		if origin == originList {
			fixOrigin = originList
		}
		back = append(back, discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: l.T("vacation.fix_new"), Style: discordgo.PrimaryButton, CustomID: vacID{Action: vacFix, Origin: fixOrigin}.String()},
		}})
	}
	switch origin {
	case originList:
		data, err := b.vacationList(ctx, l, user, saved)
		if err != nil {
			b.replyError(i, l, err)
			return
		}
		data.Flags = 0 // updating the ephemeral message keeps it ephemeral
		data.Components = append(data.Components, back...)
		b.respond(i, discordgo.InteractionResponseUpdateMessage, data)
	case originText:
		b.respond(i, discordgo.InteractionResponseUpdateMessage, &discordgo.InteractionResponseData{
			Content: saved + "\n" + l.T("vacation.see", "command", b.vacationMention()), Components: back,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
		})
	default:
		b.ephemeral(i, saved+"\n"+l.T("vacation.see", "command", b.vacationMention()))
	}
}

// vacationProblem says why a vacation wasn't saved, with a button to fix what was typed and, when
// it clashes with another of theirs, one to change that one instead. Saving from there updates
// this message, with the list again if it came from the list (origin).
func vacationProblem(l *i18n.Locale, text string, clash *api.Vacation, origin string, editID int64) *discordgo.InteractionResponseData {
	if origin != originList {
		origin = originText
	}
	fix := l.T("vacation.fix")
	if clash != nil {
		fix = l.T("vacation.fix_new")
	}
	row := []discordgo.MessageComponent{
		discordgo.Button{Label: fix, Style: discordgo.PrimaryButton, CustomID: vacID{Action: vacFix, ID: editID, Origin: origin}.String()},
	}
	if clash != nil && !clash.SetByAdmin && clash.ID != 0 {
		label := l.T("vacation.edit_other", "date", shortDate(l, clash.From))
		row = append(row, discordgo.Button{Label: truncate(label, 80), Style: discordgo.SecondaryButton, CustomID: vacID{Action: vacEdit, ID: clash.ID, Origin: origin}.String()})
	}
	return &discordgo.InteractionResponseData{
		Content: text, Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: row}},
		Flags: discordgo.MessageFlagsEphemeral, AllowedMentions: &discordgo.MessageAllowedMentions{},
	}
}

// --- The list ---

// vacationList is /happyx vacation without dates: the member's vacations, a menu to pick one and
// a button to add one. top, if any, goes first: what was just done.
func (b *Bot) vacationList(ctx context.Context, l *i18n.Locale, user *discordgo.User, top string) (*discordgo.InteractionResponseData, error) {
	vs, err := b.api.UserVacations(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	return vacationListMessage(l, vs, top), nil
}

// vacationListMessage is the list of vacations vs, with top first.
func vacationListMessage(l *i18n.Locale, vs []api.Vacation, top string) *discordgo.InteractionResponseData {
	var text string
	if len(vs) == 0 {
		text = "🌴 " + l.T("vacation.none")
	} else {
		lines := []string{"🌴 **" + l.T("vacation.list_title") + "**"}
		for _, v := range vs {
			lines = append(lines, vacationLine(l, v))
		}
		text = strings.Join(lines, "\n")
	}
	own := 0
	for _, v := range vs {
		if !v.SetByAdmin {
			own++
		}
	}
	full := own >= api.MaxUpcomingVacations
	if full {
		text += "\n\n" + l.T("vacation.at_max", "max", api.MaxUpcomingVacations)
	}
	if top != "" {
		text = top + "\n\n" + text
	}
	var components []discordgo.MessageComponent
	if len(vs) > 0 {
		opts := make([]discordgo.SelectMenuOption, 0, min(len(vs), maxPickerServers))
		for _, v := range vs[:min(len(vs), maxPickerServers)] {
			desc := plainWhere(l, v)
			if v.Note != "" {
				desc += " · «" + v.Note + "»"
			}
			if v.SetByAdmin {
				desc += " · " + setByText(l, v.SetByName)
			}
			opts = append(opts, discordgo.SelectMenuOption{
				Label: truncate(vacationSpan(l, v.From, v.To), 100), Value: strconv.FormatInt(v.ID, 10),
				Description: truncate(desc, 100),
			})
		}
		components = append(components, discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.SelectMenu{CustomID: vacID{Action: vacPick, Origin: originList}.String(), Placeholder: l.T("vacation.pick"), Options: opts},
		}})
	}
	components = append(components, discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: l.T("vacation.add"), Style: discordgo.PrimaryButton, Disabled: full, CustomID: vacID{Action: vacAdd, Origin: originList}.String()},
	}})
	return &discordgo.InteractionResponseData{
		Content: text, Components: components, Flags: discordgo.MessageFlagsEphemeral,
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	}
}

// vacationView is one vacation picked in the list: change it, remove it, or go back. One an admin
// set can only be removed.
func vacationView(l *i18n.Locale, v api.Vacation) *discordgo.InteractionResponseData {
	var row []discordgo.MessageComponent
	if !v.SetByAdmin {
		row = append(row, discordgo.Button{Label: l.T("vacation.change"), Style: discordgo.SecondaryButton, CustomID: vacID{Action: vacEdit, ID: v.ID, Origin: originList}.String()})
	}
	row = append(row,
		discordgo.Button{Label: l.T("vacation.remove"), Style: discordgo.DangerButton, CustomID: vacID{Action: vacDelete, ID: v.ID, Origin: originList}.String()},
		discordgo.Button{Label: l.T("vacation.back"), Style: discordgo.SecondaryButton, CustomID: vacID{Action: vacList, Origin: originList}.String()},
	)
	return &discordgo.InteractionResponseData{
		Content: "🌴 " + vacationLine(l, v), Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: row}},
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	}
}

// findVacation is the member's vacation id, if it hasn't ended.
func (b *Bot) findVacation(ctx context.Context, userID string, id int64) (api.Vacation, bool, error) {
	vs, err := b.api.UserVacations(ctx, userID)
	if err != nil {
		return api.Vacation{}, false, err
	}
	for _, v := range vs {
		if v.ID == id {
			return v, true, nil
		}
	}
	return api.Vacation{}, false, nil
}

// handleVacation runs the vacation buttons and menu.
func (b *Bot) handleVacation(ctx context.Context, i *discordgo.InteractionCreate, id vacID) {
	l := b.userLocale(ctx, i)
	user := interactionUser(i)
	updateList := func(top string) {
		data, err := b.vacationList(ctx, l, user, top)
		if err != nil {
			b.replyError(i, l, err)
			return
		}
		data.Flags = 0
		b.respond(i, discordgo.InteractionResponseUpdateMessage, data)
	}
	switch id.Action {
	case vacList:
		updateList("")
	case vacPick:
		values := i.MessageComponentData().Values
		if len(values) != 1 {
			return
		}
		vid, err := strconv.ParseInt(values[0], 10, 64)
		if err != nil {
			return
		}
		v, ok, err := b.findVacation(ctx, user.ID, vid)
		switch {
		case err != nil:
			b.replyError(i, l, err)
		case !ok:
			updateList(l.T("vacation.gone"))
		default:
			b.respond(i, discordgo.InteractionResponseUpdateMessage, vacationView(l, v))
		}
	case vacDelete:
		v, ok, err := b.findVacation(ctx, user.ID, id.ID)
		if err != nil {
			b.replyError(i, l, err)
			return
		}
		if ok {
			if err := b.api.DeleteVacation(ctx, user.ID, id.ID); err != nil && !errors.Is(err, api.ErrNotFound) {
				b.replyError(i, l, err)
				return
			}
			updateList(l.T("vacation.removed", "dates", vacationDates(l, v.From, v.To)))
			return
		}
		updateList(l.T("vacation.gone"))
	case vacAdd:
		b.openVacationModal(ctx, i, l, user, vacationForm{}, nil, id.Origin)
	case vacEdit:
		v, ok, err := b.findVacation(ctx, user.ID, id.ID)
		switch {
		case err != nil:
			b.replyError(i, l, err)
		case !ok || v.SetByAdmin:
			b.ephemeral(i, l.T("vacation.gone"))
		default:
			b.openVacationModal(ctx, i, l, user, vacationForm{From: inputDate(v.From), To: inputDate(v.To), Where: whereOf(v), Note: v.Note}, &v, id.Origin)
		}
	case vacFix:
		d, hadDraft := b.draft(user.ID, id.ID)
		if !hadDraft { // gone after half an hour: start again from what is saved
			d = vacationDraft{editID: id.ID}
			if id.ID == 0 {
				b.openVacationModal(ctx, i, l, user, vacationForm{}, nil, id.Origin)
				return
			}
		}
		if d.editID == 0 {
			b.openVacationModal(ctx, i, l, user, d.form, nil, id.Origin)
			return
		}
		v, ok, err := b.findVacation(ctx, user.ID, d.editID)
		switch {
		case err != nil:
			b.replyError(i, l, err)
		case !ok:
			b.ephemeral(i, l.T("vacation.gone"))
		default:
			f := d.form
			if !hadDraft {
				f = vacationForm{From: inputDate(v.From), To: inputDate(v.To), Where: whereOf(v), Note: v.Note}
			}
			b.openVacationModal(ctx, i, l, user, f, &v, id.Origin)
		}
	}
}

// --- The modal ---

// openVacationModal opens the modal to add a vacation, or to change editing, filled with f.
func (b *Bot) openVacationModal(ctx context.Context, i *discordgo.InteractionCreate, l *i18n.Locale, user *discordgo.User, f vacationForm, editing *api.Vacation, origin string) {
	guilds, err := b.api.UserGuilds(ctx, user.ID)
	if err != nil {
		b.replyError(i, l, err)
		return
	}
	isStarted := editing != nil && started(*editing, b.vacationToday(ctx, i.GuildID))
	b.respond(i, discordgo.InteractionResponseModal, vacationModal(l, guilds, f, editing, isStarted, origin))
}

// vacationModal asks for a vacation's days, where it applies (with more than one server to pick)
// and the note. One that has started only changes its last day and its note.
func vacationModal(l *i18n.Locale, guilds []api.UserGuild, f vacationForm, editing *api.Vacation, isStarted bool, origin string) *discordgo.InteractionResponseData {
	id := vacID{Action: vacAddModal, Origin: origin}
	title := l.T("vacation.modal_add")
	if editing != nil {
		id = vacID{Action: vacEditModal, ID: editing.ID, Origin: origin}
		title = l.T("vacation.modal_change")
	}
	text := func(field, label, hint, value, placeholder string, required bool, max int) discordgo.MessageComponent {
		return discordgo.Label{Label: label, Description: hint, Component: discordgo.TextInput{
			CustomID: field, Style: discordgo.TextInputShort, Required: new(required), MaxLength: max, Value: value, Placeholder: placeholder,
		}}
	}
	noteHint := l.T("vacation.modal_note_hint")
	var fields []discordgo.MessageComponent
	if isStarted {
		first := editing.From
		if d, err := time.Parse(isoDate, first); err == nil {
			first = dayWithYear(l, d)
		}
		hint := l.T("vacation.modal_started", "date", first, "where", plainIn(l, *editing))
		if utf8.RuneCountInString(hint) > 100 {
			hint = l.T("vacation.modal_started_short", "date", first)
		}
		// Named when they fit: its servers, or all the member's for one in every server.
		names := guildNames(*editing, false, false)
		if editing.Everywhere {
			names = make([]string, len(guilds))
			for n, g := range guilds {
				names[n] = g.Name
			}
		}
		noteHint = l.T("vacation.modal_note_hint_yours")
		if h := l.T("vacation.modal_note_hint_named", "servers", joinAnd(l, names)); len(names) > 0 && utf8.RuneCountInString(h) <= 100 {
			noteHint = h
		}
		fields = append(fields, text(optTo, l.T("vacation.modal_to"), truncate(hint, 100), f.To, "6/1", true, 10))
	} else {
		fields = append(fields,
			text(optFrom, l.T("vacation.modal_from"), l.T("vacation.modal_from_hint"), f.From, "20/12", true, 10),
			text(optTo, l.T("vacation.modal_to"), l.T("vacation.modal_to_hint"), f.To, "6/1", true, 10),
		)
		if len(guilds) == 1 {
			if h := l.T("vacation.modal_note_hint_named", "servers", guilds[0].Name); utf8.RuneCountInString(h) <= 100 {
				noteHint = h
			} else {
				noteHint = l.T("vacation.modal_note_hint_yours")
			}
		}
		if len(guilds) > 1 {
			where := f.Where
			if len(where) == 0 {
				where = []string{whereAll}
			}
			opts := []discordgo.SelectMenuOption{{
				Label: l.T("vacation.choice_all"), Description: l.T("vacation.choice_all_hint"), Value: whereAll,
				Default: slices.Contains(where, whereAll),
			}}
			for _, g := range guilds[:min(len(guilds), maxPickerServers-1)] {
				opts = append(opts, discordgo.SelectMenuOption{Label: truncate(g.Name, 100), Value: g.DiscordID, Default: slices.Contains(where, g.DiscordID)})
			}
			one := 1
			fields = append(fields, discordgo.Label{Label: l.T("vacation.modal_where"), Description: l.T("vacation.modal_where_hint"), Component: discordgo.SelectMenu{
				CustomID: optWhere, MinValues: &one, MaxValues: len(opts), Options: opts, Required: new(true),
			}})
		}
	}
	fields = append(fields, text(optNote, l.T("vacation.modal_note"), noteHint, f.Note, "", false, maxVacationNote))
	return &discordgo.InteractionResponseData{CustomID: id.String(), Title: truncate(title, 45), Components: fields}
}

// handleVacationModal saves what the modal says.
func (b *Bot) handleVacationModal(ctx context.Context, i *discordgo.InteractionCreate, id vacID, data discordgo.ModalSubmitInteractionData) {
	l := b.userLocale(ctx, i)
	user := interactionUser(i)
	f := vacationForm{From: modalValue(data, optFrom), To: modalValue(data, optTo), Where: modalValues(data, optWhere), Note: modalValue(data, optNote)}
	if id.Action == vacAddModal {
		b.saveVacation(ctx, i, l, user, f, 0, id.Origin)
		return
	}
	v, ok, err := b.findVacation(ctx, user.ID, id.ID)
	switch {
	case err != nil:
		b.replyError(i, l, err)
		return
	case !ok:
		b.ephemeral(i, l.T("vacation.gone"))
		return
	}
	if f.From == "" { // it had started: its first day and its servers stay
		f.From, f.Where = v.From, whereOf(v)
	}
	if f.Where == nil { // a single server to pick: where it applies stays
		f.Where = whereOf(v)
	}
	b.saveVacation(ctx, i, l, user, f, v.ID, id.Origin)
}

// --- Admins' vacations ---

// notifyVacations tells members by DM about the vacations an admin set for them on the
// dashboard, in the server's language. A member with closed DMs isn't asked again.
func (b *Bot) notifyVacations(ctx context.Context) {
	ns, err := b.api.VacationNotices(ctx)
	if err != nil {
		if !errors.Is(err, api.ErrNotFound) { // an API from before vacations
			b.log.Error("list vacation notices", "err", err)
		}
		return
	}
	for _, n := range ns {
		g, err := b.api.Guild(ctx, n.GuildID)
		if err != nil {
			b.log.Error("vacation notice guild", "guild", n.GuildID, "err", err)
			continue
		}
		l := i18n.Get(g.Language)
		// Without the web's address, /happyx vacation lists it to be removed.
		key := "vacation.notice"
		if n.Changed {
			key = "vacation.notice_changed"
		}
		content := l.T(key+"_cmd", "admin", "<@"+n.SetByID+">", "server", escapeMarkdown(g.Name),
			"dates", vacationDates(l, n.From, n.To), "vacation_cmd", b.vacationMention())
		if b.webURL != "" {
			content = l.T(key, "admin", "<@"+n.SetByID+">", "server", escapeMarkdown(g.Name),
				"dates", vacationDates(l, n.From, n.To), "link", "<"+b.webURL+"/#/me>", "vacation_cmd", b.vacationMention())
		}
		msg := &discordgo.MessageSend{Content: content, AllowedMentions: &discordgo.MessageAllowedMentions{}}
		if err := b.dm(n.UserID, msg); err != nil {
			b.log.Warn("vacation notice DM", "guild", n.GuildID, "user", n.UserID, "err", err)
		}
		if err := b.api.DoneVacationNotice(ctx, n.ID); err != nil && !errors.Is(err, api.ErrNotFound) {
			b.log.Error("vacation notice done", "id", n.ID, "err", err)
		}
	}
}
