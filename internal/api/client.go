// Package api is a small client for HappyX.Api.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrConflict  = errors.New("conflict")
	ErrForbidden = errors.New("forbidden")
	ErrTooMany   = errors.New("too many requests")
	// ErrGone means the server was deleted from HappyX and the bot must leave it.
	ErrGone = errors.New("gone")
)

// Error is a non-2xx answer from the API.
type Error struct {
	Status  int
	Message string
	// Overlaps is, for a vacation that clashes with another, that other one.
	Overlaps *Vacation
	// Max is, for one vacation too many, how many there can be.
	Max int
}

func (e *Error) Error() string { return fmt.Sprintf("api: %d %s", e.Status, e.Message) }

func (e *Error) Is(target error) bool {
	switch target {
	case ErrNotFound:
		return e.Status == http.StatusNotFound
	case ErrConflict:
		return e.Status == http.StatusConflict
	case ErrForbidden:
		return e.Status == http.StatusForbidden
	case ErrTooMany:
		return e.Status == http.StatusTooManyRequests
	case ErrGone:
		return e.Status == http.StatusGone
	}
	return false
}

type Client struct {
	base string
	key  string
	http *http.Client
}

func New(baseURL, key string) *Client {
	return &Client{base: baseURL, key: key, http: &http.Client{Timeout: 10 * time.Second}}
}

type Guild struct {
	DiscordID      string `json:"discord_guild_id"`
	Name           string `json:"name"`
	AdminDiscordID string `json:"admin_discord_user_id"`
	Anonymous      bool   `json:"anonymous"`
	// NamedSince is the first day answers carry names, once anonymity was turned off: the day
	// after. Empty while the server is anonymous, or from an older API.
	NamedSince string `json:"named_since"`
	// AnonymityThreshold is the fewest people whose anonymous answers a report shows beyond
	// counts. 0 from an older API.
	AnonymityThreshold int `json:"anonymity_threshold"`
	// A lowered threshold counts from ThresholdSince (YYYY-MM-DD, the day after it was lowered);
	// answers for earlier days keep ThresholdBefore. Both empty otherwise.
	ThresholdSince  string `json:"anonymity_threshold_since,omitempty"`
	ThresholdBefore int    `json:"anonymity_threshold_before,omitempty"`
	Timezone        string `json:"timezone"`
	SurveyHour      int    `json:"survey_hour"`
	ReportFrequency string `json:"report_frequency"`
	// ReportDM is false when the main admin chose to see reports only on the web. Missing (an
	// older API) means true.
	ReportDM *bool `json:"report_dm"`
	// SurveyEnabled is false while the server hasn't started the survey: nobody gets the survey
	// or the game. A server the bot just joined starts with it off. Missing (an older API) means
	// true.
	SurveyEnabled  *bool  `json:"survey_enabled"`
	Language       string `json:"language"`
	KudosChannelID string `json:"kudos_channel_id"` // empty: where the command is used
	// TeamChannelID is where HappyX tells the team things: what admins say after a report and
	// the Monday summary. Empty means the kudos channel.
	TeamChannelID string `json:"team_channel_id"`
	// TeamSummary posts the week's summary in the team channel every Monday. Missing (an older
	// API) means false: nothing new is posted until the API knows about it.
	TeamSummary  bool  `json:"team_summary"`
	GamesEnabled bool  `json:"games_enabled"`
	WorkingDays  []int `json:"working_days"` // ISO days the survey goes out, 1 is Monday
	// SurveyMessage is the admin's own survey text with {{placeholders}}; empty means the default.
	SurveyMessage string `json:"survey_message"`
	// SurveyRoles and GameRoles narrow by role who gets the survey and who plays the game.
	SurveyRoles RoleFilter `json:"survey_roles"`
	GameRoles   RoleFilter `json:"game_roles"`
	Active      bool       `json:"active"`
}

// RoleFilter modes: everyone, only members with one of the roles, or everyone but them.
const (
	RolesEveryone = "all"
	RolesOnly     = "only"
	RolesExcept   = "except"
)

// RoleFilter narrows a setting to some Discord roles. RoleIDs is empty with RolesEveryone.
type RoleFilter struct {
	Mode    string   `json:"mode"`
	RoleIDs []string `json:"role_ids"`
}

// Everyone reports whether the filter lets every member in, as an older API's empty one does.
func (f RoleFilter) Everyone() bool { return f.Mode != RolesOnly && f.Mode != RolesExcept }

// The API's anonymity thresholds: the lowest an admin may set, and the default. Below
// SafeAnonymityThreshold an answer can point to whoever gave it, and members are told so.
const (
	MinAnonymityThreshold     = 1
	SafeAnonymityThreshold    = 3
	DefaultAnonymityThreshold = SafeAnonymityThreshold
)

// Threshold is the anonymity threshold, DefaultAnonymityThreshold from an older API that doesn't
// send one.
func (g Guild) Threshold() int {
	if g.AnonymityThreshold < MinAnonymityThreshold {
		return DefaultAnonymityThreshold
	}
	return g.AnonymityThreshold
}

// ThresholdOn is the anonymity threshold an answer for day (YYYY-MM-DD) is given under: the
// current one, or the one before a lowering that only counts from ThresholdSince.
func (g Guild) ThresholdOn(day string) int {
	if g.ThresholdSince != "" && day < g.ThresholdSince {
		return max(g.Threshold(), g.ThresholdBefore)
	}
	return g.Threshold()
}

// AnonymousOn reports whether an answer for day (YYYY-MM-DD) is anonymous: always while the
// server is, and for the days before NamedSince once anonymity was turned off.
func (g Guild) AnonymousOn(day string) bool { return g.Anonymous || day < g.NamedSince }

// NamedSoon reports whether day's answers are anonymous but anonymity was already turned off:
// names start the next day.
func (g Guild) NamedSoon(day string) bool { return !g.Anonymous && day < g.NamedSince }

// TeamChannel is where HappyX tells the team things: the team channel, or the kudos channel
// while there is none. Empty when neither is set.
func (g Guild) TeamChannel() string {
	if g.TeamChannelID != "" {
		return g.TeamChannelID
	}
	return g.KudosChannelID
}

// SendsReportDM reports whether the main admin gets the report as a DM.
func (g Guild) SendsReportDM() bool { return g.ReportDM == nil || *g.ReportDM }

// SendsSurvey reports whether the server started the survey, so members get it and the game.
func (g Guild) SendsSurvey() bool { return g.SurveyEnabled == nil || *g.SurveyEnabled }

type Member struct {
	DiscordID string `json:"discord_user_id"`
	Username  string `json:"username"`
	// DisplayName is the name the server shows for them, with their username in brackets when
	// another member of the server goes by the same name; empty from older APIs.
	DisplayName string `json:"display_name"`
	Active      bool   `json:"active"`
	// Streak is how many days in a row they answered; only filled by SurveyRecipients withStreak.
	Streak int `json:"streak"`
	// PolicyPending is true while they haven't answered in the guild since the privacy policy's
	// date; only filled by SurveyRecipients.
	PolicyPending bool `json:"policy_pending"`
}

type GuildPatch struct {
	Anonymous          *bool       `json:"anonymous,omitempty"`
	AnonymityThreshold *int        `json:"anonymity_threshold,omitempty"`
	Timezone           *string     `json:"timezone,omitempty"`
	SurveyHour         *int        `json:"survey_hour,omitempty"`
	ReportFrequency    *string     `json:"report_frequency,omitempty"`
	AdminDiscordID     *string     `json:"admin_discord_user_id,omitempty"`
	Language           *string     `json:"language,omitempty"`
	KudosChannelID     *string     `json:"kudos_channel_id,omitempty"`
	TeamChannelID      *string     `json:"team_channel_id,omitempty"`
	TeamSummary        *bool       `json:"team_summary,omitempty"`
	GamesEnabled       *bool       `json:"games_enabled,omitempty"`
	WorkingDays        []int       `json:"working_days,omitempty"`
	ReportDM           *bool       `json:"report_dm,omitempty"`
	SurveyEnabled      *bool       `json:"survey_enabled,omitempty"`
	SurveyRoles        *RoleFilter `json:"survey_roles,omitempty"`
	GameRoles          *RoleFilter `json:"game_roles,omitempty"`
}

type Report struct {
	DiscordGuildID string `json:"discord_guild_id"`
	From           string `json:"from"`
	To             string `json:"to"`
	Anonymous      bool   `json:"anonymous"`
	// A day whose anonymous answers came from fewer people than AnonymityThreshold is withheld
	// and counts only in Responses: Average, Distribution and Messages leave it out. Withheld:
	// every answer fell on such days, so only the counts are given.
	AnonymityThreshold int            `json:"anonymity_threshold"`
	Withheld           bool           `json:"withheld"`
	Responses          int            `json:"responses"`
	Respondents        int            `json:"respondents"`
	Average            float64        `json:"average"`
	Distribution       map[string]int `json:"distribution"`
	Days               []ReportDay    `json:"days"`
	Messages           []ReportMsg    `json:"messages"`
	Kudos              KudosSummary   `json:"kudos"`
	// Audience is how many people get the survey now; 0 when unknown.
	Audience int `json:"audience"`
}

// Counted is how many answers Average and Distribution cover: Responses but the withheld days'.
func (r Report) Counted() int {
	n := 0
	for _, c := range r.Distribution {
		n += c
	}
	return n
}

// KudosSummary counts the period's kudos; Highlights are the latest few, newest first.
type KudosSummary struct {
	Count      int     `json:"count"`
	Givers     int     `json:"givers"`
	Receivers  int     `json:"receivers"`
	Highlights []Kudos `json:"highlights"`
}

type Kudos struct {
	Day          string `json:"day"`
	FromID       string `json:"from_discord_user_id"`
	FromUsername string `json:"from_username"`
	// FromDisplayName and ToDisplayName are the names the server shows; empty from older APIs.
	FromDisplayName string `json:"from_display_name"`
	ToID            string `json:"to_discord_user_id"`
	ToUsername      string `json:"to_username"`
	ToDisplayName   string `json:"to_display_name"`
	Message         string `json:"message"`
}

// FromName and ToName are how HappyX names the giver and the receiver (see Member.DisplayName).
func (k Kudos) FromName() string { return orUsername(k.FromDisplayName, k.FromUsername) }
func (k Kudos) ToName() string   { return orUsername(k.ToDisplayName, k.ToUsername) }

// Name is how HappyX names the comment's author; empty for an anonymous comment.
func (m ReportMsg) Name() string { return orUsername(m.DisplayName, m.Username) }

// orUsername is the display name the API gave, or the username from an API older than display
// names.
func orUsername(displayName, username string) string {
	if displayName != "" {
		return displayName
	}
	return username
}

type ReportDay struct {
	Day       string  `json:"day"`
	Responses int     `json:"responses"`
	Average   float64 `json:"average"`
	// Withheld: that day's anonymous answers came from fewer people than the threshold, so it
	// has no average.
	Withheld bool `json:"withheld"`
	// AnonymityThreshold is the one the day was judged by: it can be above the guild's
	// current one if the guild lowered it after people answered. 0 from older APIs.
	AnonymityThreshold int `json:"anonymity_threshold"`
}

// Plotted reports whether the day has an average to show.
func (d ReportDay) Plotted() bool { return d.Responses > 0 && !d.Withheld }

// ReportMsg is a comment. An anonymous one has only its text: Day is empty and Mood 0.
type ReportMsg struct {
	Day         string `json:"day"`
	Mood        int    `json:"mood"`
	Message     string `json:"message"`
	DiscordID   string `json:"discord_user_id,omitempty"`
	Username    string `json:"username,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
}

func (c *Client) RegisterGuild(ctx context.Context, id, name, adminID string) (Guild, error) {
	var g Guild
	err := c.do(ctx, http.MethodPost, "/v1/guilds", map[string]string{
		"discord_guild_id": id, "name": name, "admin_discord_user_id": adminID,
	}, &g)
	return g, err
}

func (c *Client) Guild(ctx context.Context, id string) (Guild, error) {
	var g Guild
	err := c.do(ctx, http.MethodGet, "/v1/guilds/"+url.PathEscape(id), nil, &g)
	return g, err
}

func (c *Client) ActiveGuilds(ctx context.Context) ([]Guild, error) {
	var gs []Guild
	err := c.do(ctx, http.MethodGet, "/v1/guilds", nil, &gs)
	return gs, err
}

func (c *Client) UpdateGuild(ctx context.Context, id string, p GuildPatch) (Guild, error) {
	var g Guild
	err := c.do(ctx, http.MethodPatch, "/v1/guilds/"+url.PathEscape(id), p, &g)
	return g, err
}

func (c *Client) RemoveGuild(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v1/guilds/"+url.PathEscape(id), nil, nil)
}

// Removals lists the servers deleted from HappyX on the dashboard that the bot must leave.
func (c *Client) Removals(ctx context.Context) ([]string, error) {
	var ids []string
	err := c.do(ctx, http.MethodGet, "/v1/removals", nil, &ids)
	return ids, err
}

// DoneRemoving tells the API the bot has left a deleted server.
func (c *Client) DoneRemoving(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v1/removals/"+url.PathEscape(id), nil, nil)
}

// UpsertMember registers or renames a member. displayName is the name the server shows for
// them (nickname, else Discord display name, else username). active nil keeps an existing
// member's opt-in state; true opts them in.
func (c *Client) UpsertMember(ctx context.Context, guildID, userID, username, displayName string, active *bool) error {
	body := map[string]any{"username": username, "display_name": displayName}
	if active != nil {
		body["active"] = *active
	}
	return c.do(ctx, http.MethodPut, memberPath(guildID, userID), body, nil)
}

// SyncMember registers the member or refreshes their names and Discord roles, keeping their
// opt-in state.
func (c *Client) SyncMember(ctx context.Context, guildID, userID, username, displayName string, roleIDs []string) error {
	if roleIDs == nil {
		roleIDs = []string{}
	}
	return c.do(ctx, http.MethodPut, memberPath(guildID, userID), map[string]any{"username": username, "display_name": displayName, "role_ids": roleIDs}, nil)
}

// MemberSync is one member in a bulk SyncMembers call.
type MemberSync struct {
	ID       string `json:"discord_user_id"`
	Username string `json:"username"`
	// DisplayName is the name the server shows for them.
	DisplayName string   `json:"display_name"`
	RoleIDs     []string `json:"role_ids"`
}

// SyncMembers registers up to 1000 members or refreshes their names and roles in one
// request, keeping everyone's opt-in state.
func (c *Client) SyncMembers(ctx context.Context, guildID string, ms []MemberSync) error {
	for i := range ms {
		if ms[i].RoleIDs == nil {
			ms[i].RoleIDs = []string{}
		}
	}
	return c.do(ctx, http.MethodPut, "/v1/guilds/"+url.PathEscape(guildID)+"/members", map[string]any{"members": ms}, nil)
}

func (c *Client) RemoveMember(ctx context.Context, guildID, userID string) error {
	return c.do(ctx, http.MethodDelete, memberPath(guildID, userID), nil, nil)
}

// MemberLeft tells the API the member left the server, which also ends their dashboard access.
func (c *Client) MemberLeft(ctx context.Context, guildID, userID string) error {
	return c.do(ctx, http.MethodDelete, memberPath(guildID, userID)+"?left=true", nil, nil)
}

type Role struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Color    int    `json:"color"`
	Position int    `json:"position"`
}

// SyncRoles replaces the server's roles, which the dashboard offers when giving access.
func (c *Client) SyncRoles(ctx context.Context, guildID string, roles []Role) error {
	if roles == nil {
		roles = []Role{}
	}
	return c.do(ctx, http.MethodPut, "/v1/guilds/"+url.PathEscape(guildID)+"/roles", map[string]any{"roles": roles}, nil)
}

type Channel struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Category string `json:"category"`
	Position int    `json:"position"` // order in Discord's channel list
	CanPost  bool   `json:"can_post"`
}

// SyncChannels replaces the server's text and announcement channels, which the dashboard offers
// for the kudos channel.
func (c *Client) SyncChannels(ctx context.Context, guildID string, channels []Channel) error {
	if channels == nil {
		channels = []Channel{}
	}
	return c.do(ctx, http.MethodPut, "/v1/guilds/"+url.PathEscape(guildID)+"/channels", map[string]any{"channels": channels}, nil)
}

// Access levels, from least to most.
const (
	AccessNone   = "none"
	AccessView   = "view"   // reports
	AccessManage = "manage" // reports and settings
	AccessOwner  = "owner"  // also who has access
)

// Access returns the member's HappyX level in the server. discordAdmin is true when Discord
// says they own the server or are an Administrator.
func (c *Client) Access(ctx context.Context, guildID, userID string, discordAdmin bool) (string, error) {
	var out struct {
		Level string `json:"level"`
	}
	path := memberPath(guildID, userID) + "/access"
	if discordAdmin {
		path += "?discord_admin=true"
	}
	err := c.do(ctx, http.MethodGet, path, nil, &out)
	return out.Level, err
}

func (c *Client) Members(ctx context.Context, guildID string) ([]Member, error) {
	var ms []Member
	err := c.do(ctx, http.MethodGet, "/v1/guilds/"+url.PathEscape(guildID)+"/members", nil, &ms)
	return ms, err
}

// SurveyRecipients is Members without those the server's survey roles leave out of the daily
// survey, nor those on vacation today. withStreak adds each member's answering streak, for
// {{user.streak}}.
func (c *Client) SurveyRecipients(ctx context.Context, guildID string, withStreak bool) ([]Member, error) {
	return c.SurveyRecipientsOn(ctx, guildID, "", withStreak)
}

// SurveyRecipientsOn is SurveyRecipients with the vacations of day (YYYY-MM-DD; "" for today):
// who got that day's survey.
func (c *Client) SurveyRecipientsOn(ctx context.Context, guildID, day string, withStreak bool) ([]Member, error) {
	path := "/v1/guilds/" + url.PathEscape(guildID) + "/members?for=survey"
	if day != "" {
		path += "&day=" + url.QueryEscape(day)
	}
	if withStreak {
		path += "&with=streak"
	}
	var ms []Member
	err := c.do(ctx, http.MethodGet, path, nil, &ms)
	return ms, err
}

// GamePlayers is Members without those the server's game roles leave out of «Who's who?».
func (c *Client) GamePlayers(ctx context.Context, guildID string) ([]Member, error) {
	var ms []Member
	err := c.do(ctx, http.MethodGet, "/v1/guilds/"+url.PathEscape(guildID)+"/members?for=game", nil, &ms)
	return ms, err
}

func (c *Client) RecordMood(ctx context.Context, guildID, userID, day string, mood int, message string) (MoodEntry, error) {
	return c.recordMood(ctx, guildID, userID, map[string]any{"mood": mood, "message": message, "day": day})
}

// ChangeMood records the day's mood and keeps the comment already given that day, if any.
func (c *Client) ChangeMood(ctx context.Context, guildID, userID, day string, mood int) (MoodEntry, error) {
	return c.recordMood(ctx, guildID, userID, map[string]any{"mood": mood, "day": day})
}

func (c *Client) recordMood(ctx context.Context, guildID, userID string, body map[string]any) (MoodEntry, error) {
	var e MoodEntry
	err := c.do(ctx, http.MethodPut, memberPath(guildID, userID)+"/mood", body, &e)
	return e, err
}

// MoodEntry is one member's answer for a day.
type MoodEntry struct {
	Day     string `json:"day"`
	Mood    int    `json:"mood"`
	Message string `json:"message"`
}

// TooOld reports whether err is the API refusing a survey older than yesterday.
func TooOld(err error) bool {
	var apiErr *Error
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusBadRequest && strings.HasPrefix(apiErr.Message, "day is too old")
}

// GiveKudos records kudos from one member to another. It fails with ErrForbidden when either
// isn't a known member and ErrTooMany when the giver reached today's limit.
func (c *Client) GiveKudos(ctx context.Context, guildID, fromID, toID, message string) (Kudos, error) {
	var k Kudos
	err := c.do(ctx, http.MethodPost, "/v1/guilds/"+url.PathEscape(guildID)+"/kudos", map[string]string{
		"from_discord_user_id": fromID, "to_discord_user_id": toID, "message": message,
	}, &k)
	return k, err
}

// ClaimDispatch returns true when this caller should send the survey or report for period,
// false when it was already sent.
func (c *Client) ClaimDispatch(ctx context.Context, guildID, kind, period string) (bool, error) {
	err := c.do(ctx, http.MethodPost, "/v1/guilds/"+url.PathEscape(guildID)+"/dispatches",
		map[string]string{"kind": kind, "period": period}, nil)
	if errors.Is(err, ErrConflict) {
		var apiErr *Error
		if errors.As(err, &apiErr) && apiErr.Message == "already dispatched" {
			return false, nil
		}
	}
	return err == nil, err
}

// FinishDispatch tells the API how many people a claimed send went to and how many DMs failed.
func (c *Client) FinishDispatch(ctx context.Context, guildID, kind, period string, recipients, failed, closedDMs int) error {
	return c.do(ctx, http.MethodPut, "/v1/guilds/"+url.PathEscape(guildID)+"/dispatches/"+url.PathEscape(kind)+"/"+url.PathEscape(period),
		map[string]int{"recipients": recipients, "failed": failed, "closed_dms": closedDMs}, nil)
}

// Health is who the survey reaches now and how the last one went.
type Health struct {
	Audience   int         `json:"audience"`
	LastSurvey *LastSurvey `json:"last_survey"`
}

// LastSurvey is the latest survey sent: how many DMs failed and, of those, how many because the
// person has DMs closed.
type LastSurvey struct {
	Day        string `json:"day"`
	Recipients int    `json:"recipients"`
	Failed     int    `json:"failed"`
	ClosedDMs  int    `json:"closed_dms"`
}

// Health is what /happyx status tells admins about who the survey reaches.
func (c *Client) Health(ctx context.Context, guildID string) (Health, error) {
	var h Health
	err := c.do(ctx, http.MethodGet, "/v1/guilds/"+url.PathEscape(guildID)+"/health", nil, &h)
	return h, err
}

// DispatchSent reports whether the period was already claimed for sending. An older API without
// this call answers an error.
func (c *Client) DispatchSent(ctx context.Context, guildID, kind, period string) (bool, error) {
	err := c.do(ctx, http.MethodGet, "/v1/guilds/"+url.PathEscape(guildID)+"/dispatches/"+url.PathEscape(kind)+"/"+url.PathEscape(period), nil, nil)
	if errors.Is(err, ErrNotFound) {
		var apiErr *Error
		if errors.As(err, &apiErr) && apiErr.Message == "not dispatched" {
			return false, nil
		}
	}
	return err == nil, err
}

// ReleaseDispatch gives back a claimed send that reached nobody, so a later claim can retry it.
func (c *Client) ReleaseDispatch(ctx context.Context, guildID, kind, period string) error {
	return c.do(ctx, http.MethodDelete, "/v1/guilds/"+url.PathEscape(guildID)+"/dispatches/"+url.PathEscape(kind)+"/"+url.PathEscape(period), nil, nil)
}

// Report returns the report for [from, to]; empty strings mean the last complete period.
func (c *Client) Report(ctx context.Context, guildID, from, to string) (Report, error) {
	path := "/v1/guilds/" + url.PathEscape(guildID) + "/report"
	if from != "" || to != "" {
		path += "?" + url.Values{"from": {from}, "to": {to}}.Encode()
	}
	var r Report
	err := c.do(ctx, http.MethodGet, path, nil, &r)
	return r, err
}

// GameRound is a week of the «Who's who?» game.
type GameRound struct {
	Week           string `json:"week"`
	Question       string `json:"question"`
	Phase          string `json:"phase"` // answering, guessing or finished
	GuessingStarts string `json:"guessing_starts"`
	LastDay        string `json:"last_day"`
	Answers        int    `json:"answers"`
	MinAnswers     int    `json:"min_answers"`
	// Proposed is set when the question was drawn from the members' proposals.
	Proposed bool `json:"proposed"`
}

// API messages for the game's 409s.
const (
	MsgGameClosed = "not open now"
	MsgGamesOff   = "games are turned off in this guild"
)

// StartGameRound opens the week's round (a Monday) with question, or returns the round that
// already exists. It fails with ErrConflict when games are off or answering is over.
func (c *Client) StartGameRound(ctx context.Context, guildID, week, question string) (GameRound, error) {
	var r GameRound
	err := c.do(ctx, http.MethodPost, "/v1/guilds/"+url.PathEscape(guildID)+"/game/rounds",
		map[string]string{"week": week, "question": question}, &r)
	return r, err
}

func (c *Client) GameRound(ctx context.Context, guildID, week string) (GameRound, error) {
	var r GameRound
	err := c.do(ctx, http.MethodGet, gameRoundPath(guildID, week), nil, &r)
	return r, err
}

// AnswerGame stores a member's answer. It fails with ErrForbidden for paused members and
// ErrConflict once answers are closed or games are off.
func (c *Client) AnswerGame(ctx context.Context, guildID, week, userID, answer string) error {
	return c.do(ctx, http.MethodPut, gameRoundPath(guildID, week)+"/answers/"+url.PathEscape(userID),
		map[string]string{"answer": answer}, nil)
}

// ProposeQuestion proposes userID's question for next Monday's draw, replacing an earlier one.
// It fails with ErrForbidden for paused members and ErrConflict from Monday to Wednesday or
// when games are off.
func (c *Client) ProposeQuestion(ctx context.Context, guildID, userID, question string) error {
	return c.do(ctx, http.MethodPut, "/v1/guilds/"+url.PathEscape(guildID)+"/game/proposals/"+url.PathEscape(userID),
		map[string]string{"question": question}, nil)
}

// TeamNote is what an admin told the team in a channel after a report.
type TeamNote struct {
	ID              int64  `json:"id"`
	AuthorDiscordID string `json:"author_discord_user_id"`
	AuthorUsername  string `json:"author_username"`
	// AuthorDisplayName is the name the server shows for the author; empty from older APIs.
	AuthorDisplayName string `json:"author_display_name"`
	From              string `json:"from"`
	To                string `json:"to"`
	Body              string `json:"body"`
	ChannelID         string `json:"channel_id"`
	MessageID         string `json:"message_id"`
	PostedOn          string `json:"posted_on"`
}

// TeamNoteMaxLength is the API's limit on a note's text.
const TeamNoteMaxLength = 1000

// PublishTeamNote records a note the bot has just published in a channel. It fails with
// ErrNotFound when the author isn't a member of the guild.
func (c *Client) PublishTeamNote(ctx context.Context, guildID string, n TeamNote) (TeamNote, error) {
	var out TeamNote
	err := c.do(ctx, http.MethodPost, teamNotesPath(guildID), map[string]string{
		"author_discord_user_id": n.AuthorDiscordID, "from": n.From, "to": n.To, "body": n.Body,
		"channel_id": n.ChannelID, "message_id": n.MessageID,
	}, &out)
	return out, err
}

func (c *Client) TeamNote(ctx context.Context, guildID string, id int64) (TeamNote, error) {
	var out TeamNote
	err := c.do(ctx, http.MethodGet, teamNotesPath(guildID)+"/"+strconv.FormatInt(id, 10), nil, &out)
	return out, err
}

func (c *Client) EditTeamNote(ctx context.Context, guildID string, id int64, body string) (TeamNote, error) {
	var out TeamNote
	err := c.do(ctx, http.MethodPatch, teamNotesPath(guildID)+"/"+strconv.FormatInt(id, 10), map[string]string{"body": body}, &out)
	return out, err
}

func (c *Client) DeleteTeamNote(ctx context.Context, guildID string, id int64) error {
	return c.do(ctx, http.MethodDelete, teamNotesPath(guildID)+"/"+strconv.FormatInt(id, 10), nil, nil)
}

// CurrentTeamNote is the note the thanks card points to for answers on day: ErrNotFound if none.
func (c *Client) CurrentTeamNote(ctx context.Context, guildID, day string) (TeamNote, error) {
	var out TeamNote
	err := c.do(ctx, http.MethodGet, teamNotesPath(guildID)+"/current?"+url.Values{"day": {day}}.Encode(), nil, &out)
	return out, err
}

// PeriodTeamNote is the note already told about the report period from..to. It fails with
// ErrNotFound when there is none.
func (c *Client) PeriodTeamNote(ctx context.Context, guildID, from, to string) (TeamNote, error) {
	var out TeamNote
	err := c.do(ctx, http.MethodGet, teamNotesPath(guildID)+"?"+url.Values{"from": {from}, "to": {to}}.Encode(), nil, &out)
	return out, err
}

func teamNotesPath(guildID string) string {
	return "/v1/guilds/" + url.PathEscape(guildID) + "/team-notes"
}

func gameRoundPath(guildID, week string) string {
	return "/v1/guilds/" + url.PathEscape(guildID) + "/game/rounds/" + url.PathEscape(week)
}

func memberPath(guildID, userID string) string {
	return "/v1/guilds/" + url.PathEscape(guildID) + "/members/" + url.PathEscape(userID)
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		var e struct {
			Error    string    `json:"error"`
			Overlaps *Vacation `json:"overlaps"`
			Max      int       `json:"max"`
		}
		_ = json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&e)
		return &Error{Status: res.StatusCode, Message: e.Error, Overlaps: e.Overlaps, Max: e.Max}
	}
	if out != nil {
		return json.NewDecoder(res.Body).Decode(out)
	}
	return nil
}

// Vacation is one stretch of days, both included, when the member gets no survey or game: their
// own, in every server (Everywhere) or in Guilds, or one an admin set for them in a server
// (SetByAdmin, Guilds holds that one server).
type Vacation struct {
	ID         int64           `json:"id"`
	From       string          `json:"from"` // YYYY-MM-DD
	To         string          `json:"to"`
	Everywhere bool            `json:"everywhere"`
	Guilds     []VacationGuild `json:"guilds"`
	// Note is what the member tells the admins of those servers.
	Note       string `json:"note"`
	SetByAdmin bool   `json:"set_by_admin"`
	// SetByName is how the admin who set it is shown in its server.
	SetByName string `json:"set_by_name"`
}

// VacationGuild is one of the servers a vacation applies in.
type VacationGuild struct {
	DiscordID string `json:"discord_guild_id"`
	Name      string `json:"name"`
}

// VacationInput is a vacation to add or change: dates YYYY-MM-DD, in every server or in GuildIDs.
type VacationInput struct {
	From       string   `json:"from"`
	To         string   `json:"to"`
	Everywhere bool     `json:"everywhere"`
	GuildIDs   []string `json:"discord_guild_ids"`
	Note       string   `json:"note"`
}

// MaxUpcomingVacations is how many of their own vacations a member can have that haven't ended,
// as in the API.
const MaxUpcomingVacations = 10

// Vacations lists the vacations that apply to the member in the server and haven't ended.
func (c *Client) Vacations(ctx context.Context, guildID, userID string) ([]Vacation, error) {
	var vs []Vacation
	err := c.do(ctx, http.MethodGet, memberPath(guildID, userID)+"/vacations", nil, &vs)
	return vs, err
}

func userVacationsPath(userID string) string {
	return "/v1/users/" + url.PathEscape(userID) + "/vacations"
}

// UserVacations lists the user's vacations that haven't ended, in the servers they are still in,
// by first day: their own and the ones admins set for them.
func (c *Client) UserVacations(ctx context.Context, userID string) ([]Vacation, error) {
	var vs []Vacation
	err := c.do(ctx, http.MethodGet, userVacationsPath(userID), nil, &vs)
	return vs, err
}

// AddVacation adds one of the user's own vacations. A clash is an *Error with Overlaps, and the
// limit one with Max.
func (c *Client) AddVacation(ctx context.Context, userID string, in VacationInput) (Vacation, error) {
	var v Vacation
	err := c.do(ctx, http.MethodPost, userVacationsPath(userID), in, &v)
	return v, err
}

// ChangeVacation changes one of the user's own vacations; once it started, only its last day and
// its note.
func (c *Client) ChangeVacation(ctx context.Context, userID string, id int64, in VacationInput) (Vacation, error) {
	var v Vacation
	err := c.do(ctx, http.MethodPut, userVacationsPath(userID)+"/"+strconv.FormatInt(id, 10), in, &v)
	return v, err
}

// DeleteVacation removes one of the user's vacations, also one an admin set for them.
func (c *Client) DeleteVacation(ctx context.Context, userID string, id int64) error {
	return c.do(ctx, http.MethodDelete, userVacationsPath(userID)+"/"+strconv.FormatInt(id, 10), nil, nil)
}

// EndVacations is /happyx resume: the member's vacations that cover today in the server, their
// own and the ones admins set for them there, end yesterday. Later ones stay. It returns the
// ones it ended, as they were.
func (c *Client) EndVacations(ctx context.Context, guildID, userID string) ([]Vacation, error) {
	var vs []Vacation
	err := c.do(ctx, http.MethodDelete, memberPath(guildID, userID)+"/vacations", nil, &vs)
	return vs, err
}

// VacationNotice is a vacation an admin set on the dashboard, which the bot tells the member about.
type VacationNotice struct {
	ID      int64  `json:"id"`
	GuildID string `json:"discord_guild_id"`
	UserID  string `json:"discord_user_id"`
	SetByID string `json:"set_by_discord_user_id"`
	From    string `json:"from"`
	To      string `json:"to"`
	// Changed: the admin changed one the member was already told about.
	Changed bool `json:"changed"`
}

func (c *Client) VacationNotices(ctx context.Context) ([]VacationNotice, error) {
	var ns []VacationNotice
	err := c.do(ctx, http.MethodGet, "/v1/vacation-notices", nil, &ns)
	return ns, err
}

// DoneVacationNotice tells the API the member was told, or can't be (DMs closed).
func (c *Client) DoneVacationNotice(ctx context.Context, id int64) error {
	return c.do(ctx, http.MethodDelete, "/v1/vacation-notices/"+strconv.FormatInt(id, 10), nil, nil)
}

// MemberMoods is the member's own answers in the guild from from to to (YYYY-MM-DD, at most 31
// days), oldest first, to show only to them.
func (c *Client) MemberMoods(ctx context.Context, guildID, userID, from, to string) ([]MoodEntry, error) {
	var out []MoodEntry
	err := c.do(ctx, http.MethodGet, memberPath(guildID, userID)+"/moods?"+url.Values{"from": {from}, "to": {to}}.Encode(), nil, &out)
	return out, err
}

// UserGuild is a server the user is in, and whether they paused its survey.
type UserGuild struct {
	Guild
	Paused bool `json:"paused"`
}

// UserGuilds is the active servers the user is in, whether or not they get the survey there.
func (c *Client) UserGuilds(ctx context.Context, userID string) ([]UserGuild, error) {
	var out []UserGuild
	err := c.do(ctx, http.MethodGet, "/v1/users/"+url.PathEscape(userID)+"/guilds", nil, &out)
	return out, err
}

// ChannelPost is where the bot keeps one of its messages in a channel.
type ChannelPost struct {
	Kind      string `json:"kind"`
	ChannelID string `json:"channel_id"`
	MessageID string `json:"message_id"`
}

// PostSurvey is the kind of the daily survey's message for whoever doesn't get HappyX's DMs.
const PostSurvey = "survey"

// ChannelPost fails with ErrNotFound when the guild has no post of that kind.
func (c *Client) ChannelPost(ctx context.Context, guildID, kind string) (ChannelPost, error) {
	var out ChannelPost
	err := c.do(ctx, http.MethodGet, channelPostPath(guildID, kind), nil, &out)
	return out, err
}

// PutChannelPost records where the bot has just published the guild's post of that kind.
func (c *Client) PutChannelPost(ctx context.Context, guildID, kind, channelID, messageID string) error {
	return c.do(ctx, http.MethodPut, channelPostPath(guildID, kind), map[string]string{"channel_id": channelID, "message_id": messageID}, nil)
}

// DeleteChannelPost forgets the guild's post of that kind.
func (c *Client) DeleteChannelPost(ctx context.Context, guildID, kind string) error {
	return c.do(ctx, http.MethodDelete, channelPostPath(guildID, kind), nil, nil)
}

func channelPostPath(guildID, kind string) string {
	return "/v1/guilds/" + url.PathEscape(guildID) + "/channel-posts/" + url.PathEscape(kind)
}
