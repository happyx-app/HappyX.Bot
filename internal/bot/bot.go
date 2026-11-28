// Package bot connects Discord to HappyX.Api: it keeps guilds and members in sync, sends the
// daily survey by DM, records answers and sends the admin their report.
package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/happyx-app/HappyX.Bot/internal/api"
	"github.com/happyx-app/HappyX.Bot/internal/i18n"
	"github.com/happyx-app/HappyX.Bot/internal/schedule"
)

type Bot struct {
	dg  *discordgo.Session
	api *api.Client
	log *slog.Logger
	now func() time.Time
	// webURL is the dashboard's address, e.g. https://happyx.example.com, for links to the
	// game. Empty when the dashboard isn't deployed.
	webURL string
	// skip holds, per guild, kind and period, until when the scheduler won't ask the API to
	// claim it again: sent or claimed elsewhere, or waiting to retry. Only tick uses it.
	skip map[string]time.Time
	// aliveNotes holds, per team note ID, when its message was last seen in its channel.
	aliveNotes sync.Map
	// vacationDrafts holds, per user and vacation (0 for a new one), what they typed that couldn't
	// be saved, for «Fix».
	vacationDrafts sync.Map

	commandID atomic.Pointer[string] // /happyx's ID once registered, for clickable mentions

	mu       sync.Mutex
	welcomed map[string]bool // servers sent the setup assistant since start
}

func New(token string, client *api.Client, log *slog.Logger) (*Bot, error) {
	dg, err := discordgo.New("Bot " + token)
	if err != nil {
		return nil, err
	}
	// GuildMembers is a privileged intent: enable "Server Members Intent" in the
	// Discord developer portal.
	dg.Identify.Intents = discordgo.IntentsGuilds | discordgo.IntentsGuildMembers | discordgo.IntentsDirectMessages
	b := &Bot{dg: dg, api: client, log: log, now: time.Now, skip: map[string]time.Time{}, welcomed: map[string]bool{}}
	dg.AddHandler(b.onReady)
	dg.AddHandler(b.onGuildCreate)
	dg.AddHandler(b.onGuildDelete)
	dg.AddHandler(b.onMemberAdd)
	dg.AddHandler(b.onMemberUpdate)
	dg.AddHandler(b.onMemberRemove)
	dg.AddHandler(func(s *discordgo.Session, e *discordgo.GuildRoleCreate) { b.syncRoles(context.Background(), e.GuildID) })
	dg.AddHandler(func(s *discordgo.Session, e *discordgo.GuildRoleUpdate) { b.syncRoles(context.Background(), e.GuildID) })
	dg.AddHandler(func(s *discordgo.Session, e *discordgo.GuildRoleDelete) { b.syncRoles(context.Background(), e.GuildID) })
	dg.AddHandler(func(s *discordgo.Session, e *discordgo.ChannelCreate) { b.onChannelChange(e.GuildID) })
	dg.AddHandler(func(s *discordgo.Session, e *discordgo.ChannelUpdate) { b.onChannelChange(e.GuildID) })
	dg.AddHandler(func(s *discordgo.Session, e *discordgo.ChannelDelete) { b.onChannelChange(e.GuildID) })
	dg.AddHandler(b.onInteraction)
	return b, nil
}

// SetWebURL tells the bot where the dashboard is, so it can link members to the game and the
// privacy policy.
func (b *Bot) SetWebURL(u string) { b.webURL = strings.TrimRight(u, "/") }

// Run connects to Discord and runs the scheduler until ctx is cancelled.
func (b *Bot) Run(ctx context.Context) error {
	if err := b.dg.Open(); err != nil {
		return fmt.Errorf("discord: %w", err)
	}
	defer b.dg.Close()

	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			b.tick(ctx)
		}
	}
}

func (b *Bot) onReady(s *discordgo.Session, r *discordgo.Ready) {
	b.log.Info("connected", "user", r.User.Username, "guilds", len(r.Guilds))
	// One status for every server, so it stays in English.
	if err := s.UpdateCustomStatus("💜 How are you today? · /happyx"); err != nil {
		b.log.Warn("set status", "err", err)
	}
	cmds, err := s.ApplicationCommandBulkOverwrite(r.User.ID, "", commands())
	if err != nil {
		b.log.Error("register commands", "err", err)
		return
	}
	for _, c := range cmds {
		if c.Name == "happyx" {
			id := c.ID
			b.commandID.Store(&id)
		}
	}
}

// --- Guild and member sync ---

// onGuildCreate fires when the bot joins a server and, on every (re)connect, for each server it
// is in. Registering is idempotent and keeps the guild's settings.
func (b *Bot) onGuildCreate(s *discordgo.Session, e *discordgo.GuildCreate) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	g, err := b.api.RegisterGuild(ctx, e.ID, e.Name, e.OwnerID)
	if errors.Is(err, api.ErrGone) {
		b.leave(ctx, e.ID) // deleted from HappyX while the bot was offline
		return
	} else if err != nil {
		b.log.Error("register guild", "guild", e.ID, "err", err)
		return
	}
	b.sendRoles(ctx, e.ID, e.Roles)
	b.syncChannels(ctx, e.ID)
	n, err := b.syncMembers(ctx, e.ID)
	if err != nil {
		b.log.Error("sync members", "guild", e.ID, "err", err)
		return
	}
	b.log.Info("guild ready", "guild", e.ID, "name", e.Name, "members", n)
	if b.justJoined(e.ID, e.JoinedAt) {
		b.adoptLocale(ctx, g, e.PreferredLocale) // before the setup, so it comes in that language
		b.sendSetup(ctx, e.ID, e.OwnerID)        // after the sync, so it can count who gets the survey
	}
}

// adoptLocale sets a server the bot just joined to the language of its Discord community
// locale, when HappyX has it, instead of English. A server already set to another language (one
// that removed and added the bot again) keeps it.
func (b *Bot) adoptLocale(ctx context.Context, g api.Guild, discordLocale string) {
	l, ok := i18n.FromDiscord(discordLocale)
	if !ok || l.Code == g.Language || g.Language != i18n.Default {
		return
	}
	code := l.Code
	if _, err := b.api.UpdateGuild(ctx, g.DiscordID, api.GuildPatch{Language: &code}); err != nil {
		b.log.Error("set language from the server locale", "guild", g.DiscordID, "err", err)
	}
}

// joinedRecently is how long after joining a server GuildCreate still means "just added", and
// not a reconnect: syncing a big server's members can take a while.
const joinedRecently = 10 * time.Minute

// justJoined reports whether the bot was just added to the server, once per server and run, so
// a reconnect soon after joining doesn't send the setup assistant twice.
func (b *Bot) justJoined(guildID string, joinedAt time.Time) bool {
	if joinedAt.IsZero() || b.now().Sub(joinedAt) > joinedRecently {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.welcomed[guildID] {
		return false
	}
	b.welcomed[guildID] = true
	return true
}

// syncRoles sends the server's roles, as the session's state holds them after a role event.
func (b *Bot) syncRoles(ctx context.Context, guildID string) {
	g, err := b.dg.State.Guild(guildID)
	if err != nil {
		b.log.Error("roles from state", "guild", guildID, "err", err)
		return
	}
	b.sendRoles(ctx, guildID, g.Roles)
	b.syncChannels(ctx, guildID) // a role's permissions decide where the bot may post
}

// onChannelChange resends the server's channels when one is created, edited or deleted. DMs
// have no guild and are skipped.
func (b *Bot) onChannelChange(guildID string) {
	if guildID != "" {
		b.syncChannels(context.Background(), guildID)
	}
}

// sendRoles gives the API the roles the dashboard can grant access to. @everyone (the guild's
// own ID) and the roles of bots and integrations are left out.
func (b *Bot) sendRoles(ctx context.Context, guildID string, roles []*discordgo.Role) {
	out := make([]api.Role, 0, len(roles))
	for _, r := range roles {
		if r.ID == guildID || r.Managed {
			continue
		}
		out = append(out, api.Role{ID: r.ID, Name: r.Name, Color: r.Color, Position: r.Position})
	}
	if err := b.api.SyncRoles(ctx, guildID, out); err != nil {
		b.log.Error("sync roles", "guild", guildID, "err", err)
	}
}

// syncMembers registers every human member with their roles, a page of Discord's member list
// per API request. It doesn't change anyone's opt-in state.
func (b *Bot) syncMembers(ctx context.Context, guildID string) (int, error) {
	n, after := 0, ""
	for {
		page, err := b.dg.GuildMembers(guildID, after, 1000, discordgo.WithContext(ctx))
		if err != nil {
			return n, err
		}
		batch := make([]api.MemberSync, 0, len(page))
		for _, m := range page {
			if m.User == nil || m.User.Bot {
				continue
			}
			batch = append(batch, api.MemberSync{ID: m.User.ID, Username: m.User.Username, DisplayName: m.DisplayName(), RoleIDs: m.Roles})
			// Keep them in the session state so the survey can greet them by their server name,
			// even if the API sync below fails.
			m.GuildID = guildID
			_ = b.dg.State.MemberAdd(m)
		}
		if err := b.sendMembers(ctx, guildID, batch); err != nil {
			return n, err
		}
		n += len(batch)
		if len(page) < 1000 {
			return n, nil
		}
		after = page[len(page)-1].User.ID
	}
}

// sendMembers syncs a page of members in one request, or one by one when the API is older
// than the bulk endpoint.
func (b *Bot) sendMembers(ctx context.Context, guildID string, ms []api.MemberSync) error {
	if len(ms) == 0 {
		return nil
	}
	err := b.api.SyncMembers(ctx, guildID, ms)
	var apiErr *api.Error
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusMethodNotAllowed {
		return err
	}
	for _, m := range ms {
		if err := b.api.SyncMember(ctx, guildID, m.ID, m.Username, m.DisplayName, m.RoleIDs); err != nil {
			return err
		}
	}
	return nil
}

func (b *Bot) onGuildDelete(s *discordgo.Session, e *discordgo.GuildDelete) {
	if e.Unavailable {
		return // Discord outage, not a removal
	}
	if err := b.api.RemoveGuild(context.Background(), e.ID); err != nil && !errors.Is(err, api.ErrNotFound) {
		b.log.Error("remove guild", "guild", e.ID, "err", err)
		return
	}
	b.log.Info("removed from guild", "guild", e.ID)
}

// leaveRemoved leaves the servers whose admin deleted them from HappyX on the dashboard.
func (b *Bot) leaveRemoved(ctx context.Context) {
	ids, err := b.api.Removals(ctx)
	if err != nil {
		b.log.Error("list removals", "err", err)
		return
	}
	for _, id := range ids {
		b.leave(ctx, id)
	}
}

// leave makes the bot leave a server deleted from HappyX and tells the API once it's out.
func (b *Bot) leave(ctx context.Context, guildID string) {
	err := b.dg.GuildLeave(guildID, discordgo.WithContext(ctx))
	var re *discordgo.RESTError
	if err != nil && !(errors.As(err, &re) && re.Response != nil && re.Response.StatusCode == http.StatusNotFound) {
		b.log.Error("leave deleted guild", "guild", guildID, "err", err)
		return // retried on the next tick
	}
	if err := b.api.DoneRemoving(ctx, guildID); err != nil {
		b.log.Error("confirm removal", "guild", guildID, "err", err)
		return
	}
	b.log.Info("left guild deleted from HappyX", "guild", guildID)
}

func (b *Bot) onMemberAdd(s *discordgo.Session, e *discordgo.GuildMemberAdd) {
	if e.User == nil || e.User.Bot {
		return
	}
	ctx := context.Background()
	yes := true
	if err := b.api.UpsertMember(ctx, e.GuildID, e.User.ID, e.User.Username, e.DisplayName(), &yes); err != nil {
		b.log.Error("member join", "guild", e.GuildID, "err", err)
		return
	}
	// Someone coming back starts without the roles they had before.
	if err := b.api.SyncMember(ctx, e.GuildID, e.User.ID, e.User.Username, e.DisplayName(), e.Roles); err != nil {
		b.log.Error("member roles", "guild", e.GuildID, "err", err)
	}
}

// onMemberUpdate keeps a member's roles and names current, so access given to a role on the
// dashboard follows who has it and the dashboard shows the name the server shows.
func (b *Bot) onMemberUpdate(s *discordgo.Session, e *discordgo.GuildMemberUpdate) {
	if e.Member != nil && e.User != nil && s.State.User != nil && e.User.ID == s.State.User.ID {
		b.syncChannels(context.Background(), e.GuildID) // the bot's own roles changed where it may post
		return
	}
	if e.Member == nil || e.User == nil || e.User.Bot {
		return
	}
	if err := b.api.SyncMember(context.Background(), e.GuildID, e.User.ID, e.User.Username, e.DisplayName(), e.Roles); err != nil && !errors.Is(err, api.ErrConflict) {
		b.log.Error("member update", "guild", e.GuildID, "err", err)
	}
}

func (b *Bot) onMemberRemove(s *discordgo.Session, e *discordgo.GuildMemberRemove) {
	if e.User == nil || e.User.Bot {
		return
	}
	if err := b.api.MemberLeft(context.Background(), e.GuildID, e.User.ID); err != nil && !errors.Is(err, api.ErrNotFound) {
		b.log.Error("member leave", "guild", e.GuildID, "err", err)
	}
}

// --- Scheduler ---

func (b *Bot) tick(ctx context.Context) {
	b.leaveRemoved(ctx)
	b.notifyVacations(ctx)
	guilds, err := b.api.ActiveGuilds(ctx)
	if err != nil {
		b.log.Error("list guilds", "err", err)
		return
	}
	now := b.now()
	for k, until := range b.skip {
		if !now.Before(until) {
			delete(b.skip, k)
		}
	}
	for _, g := range guilds {
		st := schedule.Settings{Timezone: g.Timezone, SurveyHour: g.SurveyHour, ReportFrequency: g.ReportFrequency, WorkingDays: g.WorkingDays}
		// Until the admin starts the survey, members get neither the survey nor the game's DMs.
		surveyOn := g.SendsSurvey()
		if day, due := schedule.SurveyDue(st, now); due && surveyOn {
			b.dispatch(ctx, g, "survey", day, func() (delivery, error) { return b.sendSurvey(ctx, g, day) })
		}
		if from, to, due := schedule.ReportDue(st, now); due && g.SendsReportDM() {
			b.dispatch(ctx, g, "report", from, func() (delivery, error) { return b.sendReport(ctx, g, from, to) })
		}
		if g.TeamSummary && g.TeamChannel() != "" {
			if week, due := schedule.SummaryDue(st, now); due {
				b.dispatch(ctx, g, "team_summary", week, func() (delivery, error) { return b.sendTeamSummary(ctx, g, week) })
			}
		}
		if !g.GamesEnabled {
			continue
		}
		if !surveyOn {
			// With the survey off nobody gets the game's DMs, but the round still starts:
			// the team plays it on the web.
			if week, due := schedule.GameQuestionDue(st, now); due {
				b.startQuietRound(ctx, g, week)
			}
			continue
		}
		if week, due := schedule.GameQuestionDue(st, now); due {
			b.dispatch(ctx, g, "game", week, func() (delivery, error) { return b.sendGameQuestion(ctx, g, week) })
		}
		if week, due := schedule.GameGuessDue(st, now); due {
			b.dispatch(ctx, g, "game_guess", week, func() (delivery, error) { return b.sendGameGuess(ctx, g, week) })
		}
	}
}

// delivery counts the DMs of one send: who it went to, how many failed, and how many of those
// because the person has DMs closed.
type delivery struct{ recipients, failed, closed int }

const (
	// skipDone is how long the scheduler stops claiming a period that is already sent. The
	// longest a send stays due is four days (the game's guessing DM); one claim after that
	// gets a 409 and skips it again.
	skipDone = 24 * time.Hour
	// retryAfter is the wait before trying again a send that reached nobody.
	retryAfter = 5 * time.Minute
)

// dispatch runs send only if the API confirms nobody sent it yet for this period, then tells
// the API how many people it went to, how many DMs failed and how many of those because DMs are
// closed, for the dashboards and /happyx status. A send
// that failed before reaching anybody gives its claim back, so it is tried again a few times.
func (b *Bot) dispatch(ctx context.Context, g api.Guild, kind, period string, send func() (delivery, error)) {
	key := g.DiscordID + "/" + kind + "/" + period
	now := b.now()
	if now.Before(b.skip[key]) {
		return
	}
	claimed, err := b.api.ClaimDispatch(ctx, g.DiscordID, kind, period)
	if err != nil {
		b.log.Error("claim dispatch", "guild", g.DiscordID, "kind", kind, "err", err)
		return
	}
	b.skip[key] = now.Add(skipDone)
	if !claimed {
		return
	}
	d, err := send()
	if d.recipients > 0 {
		if err := b.api.FinishDispatch(ctx, g.DiscordID, kind, period, d.recipients, d.failed, d.closed); err != nil {
			b.log.Warn("report dispatch counts", "guild", g.DiscordID, "kind", kind, "period", period, "err", err)
		}
	}
	if err != nil {
		b.log.Error("dispatch", "guild", g.DiscordID, "kind", kind, "period", period, "err", err)
		if d.recipients == d.failed { // nobody got it, so trying again can't send it twice
			if err := b.api.ReleaseDispatch(ctx, g.DiscordID, kind, period); err != nil {
				b.log.Warn("release dispatch", "guild", g.DiscordID, "kind", kind, "period", period, "err", err)
				return
			}
			b.skip[key] = now.Add(retryAfter)
		}
		return
	}
	b.log.Info("dispatched", "guild", g.DiscordID, "kind", kind, "period", period, "recipients", d.recipients, "failed", d.failed)
}

// startQuietRound starts the week's «Who's who?» round without sending any DM. Starting a round
// that exists returns it, so a retry is harmless; a round started or refused is not asked again
// for a day.
func (b *Bot) startQuietRound(ctx context.Context, g api.Guild, week string) {
	key := g.DiscordID + "/game-web/" + week
	now := b.now()
	if now.Before(b.skip[key]) {
		return
	}
	_, err := b.api.StartGameRound(ctx, g.DiscordID, week, gameQuestion(i18n.Get(g.Language), week))
	if err != nil && !errors.Is(err, api.ErrConflict) {
		b.log.Error("start game round", "guild", g.DiscordID, "week", week, "err", err)
		b.skip[key] = now.Add(retryAfter)
		return
	}
	b.skip[key] = now.Add(skipDone)
}

func (b *Bot) sendSurvey(ctx context.Context, g api.Guild, day string) (delivery, error) {
	members, err := b.api.SurveyRecipients(ctx, g.DiscordID, strings.Contains(g.SurveyMessage, "user.streak"))
	if err != nil {
		return delivery{}, err
	}
	l := i18n.Get(g.Language)
	icon := b.guildIcon(g.DiscordID)
	guess := b.claimGuess(ctx, g) // on Thursday the game's guessing rides on the survey
	withGuess, reached := map[string]bool{}, 0
	d, err := b.dmEach(g, members, func(m api.Member) *discordgo.MessageSend {
		to := surveyRecipient{ID: m.DiscordID, Name: b.displayName(g.DiscordID, m), Streak: m.Streak}
		if m.PolicyPending {
			to.PolicyURL = b.policyURL()
		}
		msg := surveyMessage(l, g, day, to, icon)
		if guess != nil && guess.plays(m.DiscordID) {
			withGuess[m.DiscordID] = true
			msg = withGame(l, g, msg, guess)
		}
		return msg
	}, func(m api.Member, sent *discordgo.Message) {
		if withGuess[m.DiscordID] {
			reached++
		}
		b.closeOldSurveys(l, g, sent)
	}, "survey")
	if d.closed > 0 {
		b.ensureSurveyPost(ctx, g)
	}
	if guess != nil {
		if err != nil && d.failed == d.recipients {
			// Nobody got the survey: the game's own DM goes out instead.
			if rerr := b.api.ReleaseDispatch(ctx, g.DiscordID, "game_guess", guess.week); rerr != nil {
				b.log.Warn("release game guess", "guild", g.DiscordID, "err", rerr)
			}
		} else {
			b.sendGuessDMs(ctx, g, guess, withGuess, len(withGuess)-reached)
		}
	}
	return d, err
}

// oldSurveysChecked is how many messages before today's survey are looked at for earlier ones
// of the same server: one per working day since the last survey, plus kudos, game and the
// other servers' surveys in the same DM.
const oldSurveysChecked = 25

// closeOldSurveys runs once today's survey reached someone: their earlier surveys from this
// server can no longer be answered, so the unanswered ones turn into the closed grey card and the
// answered ones lose their buttons. Only today's survey stays open in the DM.
func (b *Bot) closeOldSurveys(l *i18n.Locale, g api.Guild, today *discordgo.Message) {
	msgs, err := b.dg.ChannelMessages(today.ChannelID, oldSurveysChecked, today.ID, "", "")
	if err != nil {
		b.log.Warn("read DM to close old surveys", "guild", g.DiscordID, "err", err)
		return
	}
	for _, m := range msgs {
		day, answered, ok := oldSurvey(m, g.DiscordID)
		if !ok || day >= surveyDay(today, g.DiscordID) {
			continue
		}
		// The game's line and button stay: guessing lasts until Sunday.
		game := carriedGame(m)
		components := []discordgo.MessageComponent{}
		if len(game.row) > 0 {
			components = append(components, discordgo.ActionsRow{Components: game.row})
		}
		edit := &discordgo.MessageEdit{Channel: m.ChannelID, ID: m.ID, Components: &components}
		if !answered || changingAnswer(m) {
			// A survey left at «Change answer» shows the question, not the answer: it closes
			// like an unanswered one, though the answer given stays saved.
			embeds := append([]*discordgo.MessageEmbed{closedEmbed(l, g.Name, day)}, game.embeds...)
			empty := ""
			edit.Embeds, edit.Content = &embeds, &empty
		}
		if _, err := b.dg.ChannelMessageEditComplex(edit); err != nil {
			b.log.Warn("close old survey", "guild", g.DiscordID, "err", err)
		}
	}
}

// oldSurvey reads a DM for a survey of guildID that still has buttons to answer or change it:
// its day, and whether it was answered (it shows the answer, not the faces). A paused survey's
// «Get it again» is left alone: it still works after the day has passed.
func oldSurvey(m *discordgo.Message, guildID string) (day string, answered, ok bool) {
	for _, id := range surveyIDs(m) {
		if id.GuildID != guildID {
			return "", false, false
		}
		switch id.Action {
		case actionMood:
			return id.Day, false, true
		case actionNote, actionChange, actionRemood: // faces from «change»: the answer stands
			day, answered, ok = id.Day, true, true
		}
	}
	return day, answered, ok
}

// changingAnswer reports whether m shows the faces of «Change answer».
func changingAnswer(m *discordgo.Message) bool {
	for _, id := range surveyIDs(m) {
		if id.Action == actionRemood {
			return true
		}
	}
	return false
}

// surveyDay is the day of a survey message of guildID, or "" if it isn't one.
func surveyDay(m *discordgo.Message, guildID string) string {
	for _, id := range surveyIDs(m) {
		if id.GuildID == guildID {
			return id.Day
		}
	}
	return ""
}

// surveyIDs are the survey custom IDs of a message's buttons.
func surveyIDs(m *discordgo.Message) []surveyID {
	var ids []surveyID
	for _, c := range m.Components {
		row, ok := c.(*discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, rc := range row.Components {
			if btn, ok := rc.(*discordgo.Button); ok {
				if id, ok := parseSurveyID(btn.CustomID); ok {
					ids = append(ids, id)
				}
			}
		}
	}
	return ids
}

// policyURL is the privacy policy on the dashboard, or empty without WEB_URL.
func (b *Bot) policyURL() string {
	if b.webURL == "" {
		return ""
	}
	return b.webURL + "/#/privacy-policy"
}

// guildName is the server's name as Discord has it cached, or empty.
func (b *Bot) guildName(guildID string) string {
	if g, err := b.dg.State.Guild(guildID); err == nil {
		return g.Name
	}
	return ""
}

// guildIcon is the server's icon URL, or empty when it has none or isn't cached.
func (b *Bot) guildIcon(guildID string) string {
	if g, err := b.dg.State.Guild(guildID); err == nil {
		return g.IconURL("256")
	}
	return ""
}

// displayName is the member's name as the server shows it: their server nickname, else their
// Discord display name, else their username. Without them in the session state it is the one
// HappyX stored.
func (b *Bot) displayName(guildID string, m api.Member) string {
	if dm, err := b.dg.State.Member(guildID, m.DiscordID); err == nil && dm.User != nil {
		return dm.DisplayName()
	}
	if m.DisplayName != "" {
		return m.DisplayName
	}
	return m.Username
}

func (b *Bot) sendReport(ctx context.Context, g api.Guild, from, to string) (delivery, error) {
	r, err := b.api.Report(ctx, g.DiscordID, from, to)
	if err != nil {
		return delivery{}, err
	}
	// A period without a single answer or kudo has nothing to report, for example while the
	// survey is off: the admin gets no DM for it.
	if r.Responses == 0 && r.Kudos.Count == 0 {
		b.log.Info("report skipped: nothing in the period", "guild", g.DiscordID, "from", from, "to", to)
		return delivery{}, nil
	}
	if err := b.dm(g.AdminDiscordID, reportMessageWith(i18n.Get(g.Language), g, r, b.reportOptions(ctx, g, r, true))); err != nil {
		return delivery{recipients: 1, failed: 1}, err
	}
	return delivery{recipients: 1}, nil
}

func (b *Bot) dm(userID string, msg *discordgo.MessageSend) error {
	_, err := b.dmMessage(userID, msg)
	return err
}

// dmMessage sends msg to the user by DM and returns it as sent.
func (b *Bot) dmMessage(userID string, msg *discordgo.MessageSend) (*discordgo.Message, error) {
	ch, err := b.dg.UserChannelCreate(userID)
	if err != nil {
		return nil, err
	}
	return b.dg.ChannelMessageSendComplex(ch.ID, msg)
}
