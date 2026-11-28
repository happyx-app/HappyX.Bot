package bot

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/happyx-app/HappyX.Bot/internal/api"
	"github.com/happyx-app/HappyX.Bot/internal/i18n"
)

func TestReportMessageAttachesImage(t *testing.T) {
	g := api.Guild{DiscordID: "100000000000000001", Name: "Test"}
	r := api.Report{From: "2026-10-19", To: "2026-10-25", Responses: 1, Respondents: 1, Average: 4,
		Distribution: map[string]int{"4": 1},
		Days:         []api.ReportDay{{Day: "2026-10-19", Responses: 1, Average: 4}},
		Messages:     []api.ReportMsg{{Day: "2026-10-19", Mood: 4, Message: "bien"}}}
	msg := reportMessage(i18n.Get("es"), g, r)
	if len(msg.Files) != 1 || msg.Embeds[0].Image == nil || msg.Embeds[0].Image.URL != "attachment://"+msg.Files[0].Name {
		t.Fatalf("report should embed the attached PNG: %+v", msg.Embeds[0])
	}
	if !strings.Contains(msg.Embeds[0].Description, "> 🙂 bien") {
		t.Fatalf("comments should be quoted in the description: %q", msg.Embeds[0].Description)
	}
}

// A busy server's comments must still fit Discord's embed limits.
func TestReportMessageFitsDiscordLimits(t *testing.T) {
	r := api.Report{From: "2026-10-01", To: "2026-10-31", Responses: 500, Respondents: 120, Average: 3.4,
		Distribution: map[string]int{"3": 500}}
	for i := 0; i < 400; i++ {
		r.Messages = append(r.Messages, api.ReportMsg{Day: "2026-10-19", Mood: 1 + i%5,
			Message: strings.Repeat("palabra ", 80), Username: "someone_with_a_long_name"})
	}
	r.Kudos = api.KudosSummary{Count: 60, Givers: 30, Receivers: 25}
	for i := 0; i < 5; i++ {
		r.Kudos.Highlights = append(r.Kudos.Highlights, api.Kudos{Day: "2026-10-19", Message: strings.Repeat("gracias ", 40),
			FromUsername: "someone_with_a_long_name", ToUsername: "someone_else_with_a_long_name"})
	}
	e := reportMessage(i18n.Get("es"), api.Guild{Name: strings.Repeat("x", 100)}, r).Embeds[0]
	total := len([]rune(e.Title)) + len([]rune(e.Description)) + len([]rune(e.Footer.Text))
	if len([]rune(e.Description)) > 4096 || total > 6000 {
		t.Fatalf("description %d, total %d characters", len([]rune(e.Description)), total)
	}
	if !strings.Contains(e.Description, "comentarios más") {
		t.Fatal("should say how many comments were left out")
	}
}

func TestReportMessageKudos(t *testing.T) {
	r := api.Report{From: "2026-10-19", To: "2026-10-25", Anonymous: true,
		Kudos: api.KudosSummary{Count: 7, Givers: 3, Receivers: 2, Highlights: []api.Kudos{
			// bea's name comes from an API older than display names: the username stands in.
			{Day: "2026-10-23", FromID: "1", FromUsername: "ana.garcia_corp", FromDisplayName: "Ana", ToID: "2", ToUsername: "bea", Message: "gracias por el cable\ncon el despliegue"},
			// Two Davids: the API tells them apart by username.
			{Day: "2026-10-22", FromID: "3", FromUsername: "david.garcia", FromDisplayName: "David (david.garcia)", ToID: "4", ToUsername: "david.moreno", ToDisplayName: "David (david.moreno)", Message: "gracias"},
		}}}
	d := reportMessage(i18n.Get("es"), api.Guild{Name: "Test"}, r).Embeds[0].Description
	for _, want := range []string{"### 🙌 Kudos", "**7** kudos · **2** personas", "> gracias por el cable\n> con el despliegue", "-# Ana → bea · vi 23 oct", "-# David (david.garcia) → David (david.moreno) · ju 22 oct", "y 5 kudos más"} {
		if !strings.Contains(strings.ToLower(d), strings.ToLower(want)) {
			t.Errorf("missing %q in:\n%s", want, d)
		}
	}
	if strings.Contains(reportMessage(i18n.Get("es"), api.Guild{}, api.Report{}).Embeds[0].Description, "Kudos") {
		t.Error("no kudos section without kudos")
	}
}

func TestKudosMessages(t *testing.T) {
	l := i18n.Get("es")
	ana := kudosPerson{ID: "200000000000000001", Name: "Ana", Avatar: "https://cdn/ana.png"}
	bea := kudosPerson{ID: "200000000000000002", Name: "Bea", Avatar: "https://cdn/bea.png"}
	card := kudosCard(l, ana, bea, "gracias @everyone", nil)
	e := card.Embeds[0]
	if e.Title != "🎉 ¡Kudos para Bea!" || e.Description != "> gracias @everyone" || e.Thumbnail == nil || e.Thumbnail.URL != bea.Avatar {
		t.Fatalf("card: %+v", e)
	}
	if len(e.Fields) != 2 || e.Fields[0].Value != "<@200000000000000001>" || e.Fields[1].Value != "<@200000000000000002>" {
		t.Fatalf("card fields: %+v %+v", e.Fields[0], e.Fields[1])
	}
	if e.Footer == nil || e.Footer.Text != "🙌 Da los tuyos con /happyx kudos" {
		t.Fatalf("card footer: %+v", e.Footer)
	}
	if card.AllowedMentions == nil || len(card.AllowedMentions.Parse) != 0 {
		t.Fatal("the card must not ping anyone")
	}
	if len(card.Components) != 0 || strings.Contains(e.Description, "-#") {
		t.Fatal("a kudos from /happyx kudos has no origin")
	}
	card = kudosCard(l, ana, bea, "gracias", &kudosOrigin{ChannelID: "400000000000000002", Link: "https://discord.com/channels/1/2/3"})
	if !strings.Contains(card.Embeds[0].Description, "\n-# Por su mensaje en <#400000000000000002>") {
		t.Fatalf("card from a message: %q", card.Embeds[0].Description)
	}
	if btn := card.Components[0].(discordgo.ActionsRow).Components[0].(discordgo.Button); btn.Style != discordgo.LinkButton || btn.URL != "https://discord.com/channels/1/2/3" {
		t.Fatalf("card should link to the message: %+v", btn)
	}
	dm := kudosDM(l, api.Guild{Name: "Equipo"}, ana, "gracias", "https://discord.com/channels/1/2/3", "kudos")
	d := dm.Embeds[0]
	if d.Description != "> gracias" || d.Thumbnail.URL != ana.Avatar || d.Fields[1].Value != "Equipo" {
		t.Fatalf("dm: %+v", d)
	}
	btn := dm.Components[0].(discordgo.ActionsRow).Components[0].(discordgo.Button)
	if btn.Style != discordgo.LinkButton || btn.URL != "https://discord.com/channels/1/2/3" || btn.Label != "Verlo en #kudos" {
		t.Fatalf("dm should link to the card: %+v", btn)
	}
	// Without the channel's name, and without avatars.
	dm = kudosDM(l, api.Guild{Name: "Equipo"}, kudosPerson{ID: "1", Name: "x"}, "gracias", "https://x", "")
	if btn := dm.Components[0].(discordgo.ActionsRow).Components[0].(discordgo.Button); btn.Label != "Verlo en el servidor" || dm.Embeds[0].Thumbnail != nil {
		t.Fatalf("fallbacks: %+v %+v", btn, dm.Embeds[0].Thumbnail)
	}
}

func TestKudosCommand(t *testing.T) {
	var kudos, config *discordgo.ApplicationCommandOption
	for _, o := range commands()[0].Options {
		switch o.Name {
		case cmdKudos:
			kudos = o
		case cmdConfig:
			config = o
		}
	}
	if kudos == nil || len(kudos.Options) != 2 || !kudos.Options[0].Required || !kudos.Options[1].Required {
		t.Fatalf("/happyx kudos needs a required user and message: %+v", kudos)
	}
	if kudos.Options[0].Type != discordgo.ApplicationCommandOptionUser || kudos.Options[1].MaxLength != kudosMaxLength {
		t.Fatalf("kudos options: %+v %+v", kudos.Options[0], kudos.Options[1])
	}
	configOpts := map[string]*discordgo.ApplicationCommandOption{}
	for _, o := range config.Options {
		configOpts[o.Name] = o
	}
	if o := configOpts[optKudosChan]; o == nil || o.Type != discordgo.ApplicationCommandOptionChannel {
		t.Fatalf("/happyx config should take a kudos channel: %+v", o)
	}
	if o := configOpts[optWorkDays]; o == nil || len(o.Choices) != len(workingDayPresets) {
		t.Fatalf("/happyx config should offer the working day presets: %+v", o)
	}
	if o := configOpts[optGames]; o == nil || o.Type != discordgo.ApplicationCommandOptionBoolean {
		t.Fatalf("/happyx config should turn games on and off: %+v", o)
	}
}

func TestGameIDs(t *testing.T) {
	id := gameID{Action: gameAnswer, GuildID: "100000000000000001", Week: "2026-10-19"}
	if got, ok := parseGameID(id.String()); !ok || got != id {
		t.Fatalf("round trip: %+v %v", got, ok)
	}
	for _, bad := range []string{"hx:mood:1:2026-10-19:3", "hxg:other:1:2026-10-19", "hxg:answer:1:monday", "hxg:answer:1"} {
		if _, ok := parseGameID(bad); ok {
			t.Errorf("%q should not parse", bad)
		}
	}
	// A survey ID is never taken for a game one, and vice versa.
	if _, ok := parseSurveyID(id.String()); ok {
		t.Error("game ID parsed as a survey ID")
	}
}

func TestGameProposals(t *testing.T) {
	l := i18n.Get("es")
	g := api.Guild{DiscordID: "100000000000000001", Name: "Equipo"}
	r := api.GameRound{Week: "2026-10-19", Question: "¿Tu olor favorito?", Answers: 5}
	buttons := func(m *discordgo.MessageSend) []discordgo.Button {
		var out []discordgo.Button
		for _, c := range m.Components[0].(discordgo.ActionsRow).Components {
			out = append(out, c.(discordgo.Button))
		}
		return out
	}
	// Thursday: guess on the web, and propose next week's question from Discord.
	bs := buttons(gameGuessMessage(l, g, r, "https://web/#/game/1"))
	if len(bs) != 2 || bs[0].URL == "" {
		t.Fatalf("guess DM buttons: %+v", bs)
	}
	id, ok := parseGameID(bs[1].CustomID)
	if !ok || id.Action != gamePropose || id.GuildID != g.DiscordID {
		t.Fatalf("propose button: %q", bs[1].CustomID)
	}
	modal := gameModal(l, id)
	if mid, ok := parseGameID(modal.CustomID); !ok || mid.Action != gameProposeModal || modal.Title != l.T("game.propose_modal_title") {
		t.Fatalf("propose modal: %+v", modal)
	}
	// Without enough answers (or a dashboard) the DM only asks for a question.
	if m := gameGuessMessage(l, g, r, ""); len(buttons(m)) != 1 || strings.Contains(m.Content, r.Question) {
		t.Fatalf("proposal-only DM: %+v", m)
	}
	// A drawn proposal is announced as the team's, without saying whose.
	if m := gameQuestionMessage(l, g, api.GameRound{Week: r.Week, Question: r.Question, Proposed: true}, ""); !strings.Contains(m.Content, l.T("game.proposed")) {
		t.Fatalf("proposed question DM: %q", m.Content)
	}
	if m := gameQuestionMessage(l, g, r, ""); strings.Contains(m.Content, l.T("game.proposed")) {
		t.Fatalf("bot's question announced as proposed: %q", m.Content)
	}
}

func TestGameQuestionRotates(t *testing.T) {
	l := i18n.Get("es")
	seen := map[string]bool{}
	week, _ := time.Parse("2006-01-02", "2026-10-19")
	for i := 0; i < 20; i++ {
		q := gameQuestion(l, week.AddDate(0, 0, 7*i).Format("2006-01-02"))
		if strings.HasPrefix(q, "game.q.") || seen[q] {
			t.Fatalf("week %d: %q missing or repeated", i, q)
		}
		seen[q] = true
	}
}

// cmd/preview builds every scene in every language; none may be empty.
func TestPreviews(t *testing.T) {
	for _, code := range i18n.Codes() {
		for _, p := range Previews(code) {
			if p.Modal != nil {
				if p.Modal.Title == "" || len(p.Modal.Components) == 0 {
					t.Errorf("%s: modal %q is empty", code, p.Title)
				}
				continue
			}
			if p.Msg == nil || (p.Msg.Content == "" && len(p.Msg.Embeds) == 0 && len(p.Msg.Components) == 0) {
				t.Errorf("%s: %q is empty", code, p.Title)
			}
		}
	}
}

func TestAnsweredMessage(t *testing.T) {
	es := i18n.Get("es")
	g := api.Guild{Name: "Equipo"}
	id := surveyID{Action: actionMood, GuildID: "1", Day: "2026-10-23", Mood: 4}
	a := answeredMessage(es, g, id, "Ana", "")
	e := a.Embeds[0]
	if a.Content != "" || e.Description != "### 🙂 ¡Gracias, Ana!\nApuntado: **Bien**." {
		t.Fatalf("answered: %q %q", a.Content, e.Description)
	}
	if got := buttonIDs(a.Components); len(got) != 2 || got[0].Action != actionNote || got[1].Action != actionChange || got[1].Mood != 4 {
		t.Fatalf("answered buttons: %+v", got)
	}
	// With a comment, only «Change answer» stays.
	a = answeredMessage(es, g, id, "Ana", "buena semana\ny tanto")
	if e := a.Embeds[0]; !strings.HasSuffix(e.Description, "\n> buena semana\n> y tanto") {
		t.Fatalf("commented: %q", e.Description)
	}
	if got := buttonIDs(a.Components); len(got) != 1 || got[0].Action != actionChange {
		t.Fatalf("commented buttons: %+v", got)
	}
}

// buttonIDs are the survey IDs of the buttons in components.
func buttonIDs(components []discordgo.MessageComponent) []surveyID {
	return surveyIDs(received(components))
}

// received is a message with these components as Discord sends it back: decoded from JSON,
// with pointers to each component.
func received(components []discordgo.MessageComponent) *discordgo.Message {
	raw, err := json.Marshal(map[string]any{"components": components})
	if err != nil {
		panic(err)
	}
	var m discordgo.Message
	if err := json.Unmarshal(raw, &m); err != nil {
		panic(err)
	}
	return &m
}

func TestSurveyOffersOptions(t *testing.T) {
	es := i18n.Get("es")
	g := api.Guild{DiscordID: "100000000000000001", Name: "Equipo", Anonymous: true}
	msg := surveyMessage(es, g, "2026-10-23", surveyRecipient{ID: "2", Name: "Ana"}, "")
	ids := buttonIDs(msg.Components)
	if len(ids) != 6 || ids[5].Action != actionOptions {
		t.Fatalf("survey buttons: five faces and «Options»: %+v", ids)
	}
	for _, id := range ids {
		if id.Action == actionStop {
			t.Fatal("the survey no longer stops with one click")
		}
	}
}

func TestOptions(t *testing.T) {
	es := i18n.Get("es")
	g := api.Guild{DiscordID: "100000000000000001", Name: "Equipo", Anonymous: true, Timezone: "Europe/Madrid", SurveyHour: 13, WorkingDays: presetDays("mon_fri")}
	b := &Bot{webURL: "https://happyx.example.com", now: func() time.Time { return time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC) }}
	o := b.optionsMessage(es, g, "2026-10-23", "500000000000000001")
	if o.Flags&discordgo.MessageFlagsEphemeral == 0 {
		t.Fatal("the options are only for whoever pressed the button")
	}
	if !strings.Contains(o.Content, "**Equipo** · De lunes a viernes a las 13:00 (Europe/Madrid).") || !strings.Contains(o.Content, "nunca quién ha respondido qué") {
		t.Fatalf("options text: %q", o.Content)
	}
	ids := buttonIDs(o.Components)
	if len(ids) != 2 || ids[0].Action != actionVacation || ids[1].Action != actionPause || ids[1].Msg != "500000000000000001" {
		t.Fatalf("options buttons: %+v", ids)
	}
	row := o.Components[0].(discordgo.ActionsRow).Components
	if link := row[2].(discordgo.Button); link.URL != "https://happyx.example.com/#/me?g=100000000000000001" {
		t.Fatalf("evolution link: %+v", link)
	}
	// Pausing asks first, with the pause last; the paused card can bring the survey back.
	c := pauseConfirm(es, g, ids[1])
	if got := buttonIDs(c.Components); len(got) != 2 || got[0].Action != actionCancel || got[1].Action != actionPauseOK || got[1].Msg != ids[1].Msg {
		t.Fatalf("pause confirm: %+v", got)
	}
	p := pausedEdit(es, g, "2026-10-23", "1", "2")
	if got := buttonIDs(*p.Components); len(got) != 1 || got[0].Action != actionResume {
		t.Fatalf("paused card: %+v", got)
	}
	// Without the web there is no link.
	if row := (&Bot{}).optionsButtons(es, g, "2026-10-23", "", true)[0].(discordgo.ActionsRow).Components; len(row) != 2 {
		t.Fatalf("no web, no link: %+v", row)
	}
}

func TestSurveyOpen(t *testing.T) {
	g := api.Guild{Timezone: "Europe/Madrid"}
	now := time.Date(2026, 10, 23, 23, 30, 0, 0, time.UTC) // already the 24th in Madrid
	for day, want := range map[string]bool{"2026-10-24": true, "2026-10-23": true, "2026-10-22": false, "2026-10-25": false} {
		if got := surveyOpen(g, day, now); got != want {
			t.Errorf("%s open: %v, want %v", day, got, want)
		}
	}
}

func TestOldSurvey(t *testing.T) {
	es := i18n.Get("es")
	g := api.Guild{DiscordID: "100000000000000001", Name: "Equipo", Anonymous: true}
	other := api.Guild{DiscordID: "100000000000000009", Name: "Otro"}
	asMessage := func(d *discordgo.InteractionResponseData) *discordgo.Message { return received(d.Components) }
	open := received(surveyMessage(es, g, "2026-10-22", surveyRecipient{}, "").Components)
	if day, answered, ok := oldSurvey(open, g.DiscordID); !ok || answered || day != "2026-10-22" {
		t.Fatalf("unanswered survey: %q %v %v", day, answered, ok)
	}
	done := asMessage(answeredMessage(es, g, surveyID{Action: actionMood, GuildID: g.DiscordID, Day: "2026-10-21", Mood: 3}, "Ana", "x"))
	if day, answered, ok := oldSurvey(done, g.DiscordID); !ok || !answered || day != "2026-10-21" {
		t.Fatalf("answered survey: %q %v %v", day, answered, ok)
	}
	// «Change answer» left without choosing a face: the answer given still stands.
	answer := &discordgo.Message{Embeds: answeredMessage(es, g, surveyID{Action: actionMood, GuildID: g.DiscordID, Day: "2026-10-21", Mood: 3}, "Ana", "Semana intensa").Embeds}
	changing := asMessage(changeMessage(es, g, "2026-10-21", surveyRecipient{Name: "Ana"}, "", answeredQuote(answer)))
	if day, answered, ok := oldSurvey(changing, g.DiscordID); !ok || !answered || day != "2026-10-21" {
		t.Fatalf("survey being changed: %q %v %v", day, answered, ok)
	}
	if _, _, ok := oldSurvey(open, other.DiscordID); ok {
		t.Fatal("another server's survey is left alone")
	}
	paused := pausedEdit(es, g, "2026-10-20", "1", "2")
	if _, _, ok := oldSurvey(received(*paused.Components), g.DiscordID); ok {
		t.Fatal("a paused survey keeps «Get it again»")
	}
	if _, _, ok := oldSurvey(asMessage(closedSurvey(es, g, "2026-10-20")), g.DiscordID); ok {
		t.Fatal("a closed survey has nothing left to close")
	}
	if got := closedSurvey(es, g, "2026-10-22").Embeds[0].Author.Name; got != "Equipo · Encuesta del jueves, 22 de octubre" {
		t.Fatalf("closed title: %q", got)
	}
}

func TestNoteModalSaysWhoReads(t *testing.T) {
	es := i18n.Get("es")
	label := func(g api.Guild) string {
		m := noteModal(es, g, surveyID{Action: actionNote, GuildID: "1", Day: "2026-10-23", Mood: 4})
		return m.Components[0].(discordgo.ActionsRow).Components[0].(discordgo.TextInput).Label
	}
	if got := label(api.Guild{Anonymous: true}); got != "Lo leen los admins, sin tu nombre" {
		t.Fatalf("anonymous: %q", got)
	}
	if got := label(api.Guild{}); got != "Lo leen los admins, con tu nombre" {
		t.Fatalf("named: %q", got)
	}
}

func TestDecimalsAndDates(t *testing.T) {
	es, en := i18n.Get("es"), i18n.Get("en")
	if es.Decimal(3.66) != "3,7" || en.Decimal(3.66) != "3.7" {
		t.Fatalf("decimals: %s %s", es.Decimal(3.66), en.Decimal(3.66))
	}
	if got := shortDate(es, "2026-10-19"); got != "19 oct" {
		t.Fatalf("short date: %q", got)
	}
}

func TestWorkingDaysText(t *testing.T) {
	en, es := i18n.Get("en"), i18n.Get("es")
	for _, c := range []struct {
		l    *i18n.Locale
		days []int
		want string
	}{
		{en, nil, "Mon–Fri"},
		{en, []int{1, 2, 3, 4, 5}, "Mon–Fri"},
		{es, []int{1, 2, 3, 4, 5, 6}, "lu–sá"},
		{en, []int{7, 1, 2, 3, 4}, "Sun–Thu"},
		{en, []int{1, 3, 5}, "Mon, Wed, Fri"},
		{en, []int{1, 2, 4, 5, 6}, "Mon, Tue, Thu–Sat"},
		{en, []int{6, 7}, "Sat, Sun"},
		{en, []int{1, 2, 3, 4, 5, 6, 7}, "every day"},
		{es, []int{1, 2, 3, 4, 5, 6, 7}, "cada día"},
	} {
		if got := workingDaysText(c.l, c.days); got != c.want {
			t.Errorf("%v: got %q, want %q", c.days, got, c.want)
		}
	}
}

func TestSurveyMessage(t *testing.T) {
	es := i18n.Get("es")
	g := api.Guild{DiscordID: "1", Name: "Equipo", Anonymous: true}
	ana := surveyRecipient{ID: "2", Name: "Ana", Streak: 5}

	// No custom message: a greeting and the question in the guild's language, on a card with
	// the server and the privacy notice.
	def := surveyMessage(es, g, "2026-10-23", ana, "https://cdn/icon.png")
	e := def.Embeds[0]
	if e.Description != "### 👋 ¡Hola, Ana!\n¿Cómo te encuentras hoy?" || e.Author.Name != "Equipo · Encuesta diaria" {
		t.Fatalf("default: %q %q", e.Description, e.Author.Name)
	}
	if e.Thumbnail == nil || e.Thumbnail.URL != "https://cdn/icon.png" || e.Footer.Text != "🔒 Respuesta anónima" || len(e.Fields) != 0 {
		t.Fatalf("icon, notice or fields: %+v %+v %+v", e.Thumbnail, e.Footer, e.Fields)
	}
	// The mood buttons show just their emoji.
	for _, c := range def.Components[0].(discordgo.ActionsRow).Components {
		if btn := c.(discordgo.Button); btn.Label != "" || btn.Emoji == nil {
			t.Fatalf("mood button: %+v", btn)
		}
	}
	if e := surveyMessage(es, g, "2026-10-23", ana, "").Embeds[0]; e.Thumbnail != nil {
		t.Fatalf("no icon: %+v", e.Thumbnail)
	}

	g.SurveyMessage = "Hola {{user.name}} ({{ user.mention }}), {{weekday}} — {{date}} en {{guild.name}}: {{user.streak}} días. {{user.nope}} @everyone"
	msg := surveyMessage(es, g, "2026-10-23", ana, "")
	want := "Hola Ana (<@2>), viernes — viernes, 23 de octubre en Equipo: 5 días. {{user.nope}} @everyone"
	if got := msg.Embeds[0].Description; got != want {
		t.Fatalf("custom:\n got %q\nwant %q", got, want)
	}
	// The service always adds the mood buttons and «Don't ask me again», and nothing pings.
	if len(msg.Components) != 2 || msg.AllowedMentions == nil || len(msg.AllowedMentions.Parse) != 0 {
		t.Fatalf("components or mentions: %+v %+v", msg.Components, msg.AllowedMentions)
	}
	// No policy link unless the API says they haven't answered since the policy's date.
	if row := msg.Components[1].(discordgo.ActionsRow); len(row.Components) != 1 {
		t.Fatalf("second row without a policy: %+v", row.Components)
	}
	first := ana
	first.PolicyURL = "https://happyx.example.com/#/privacy-policy"
	row := surveyMessage(es, g, "2026-10-23", first, "").Components[1].(discordgo.ActionsRow)
	if len(row.Components) != 2 {
		t.Fatalf("second row with a policy: %+v", row.Components)
	}
	if b := row.Components[1].(discordgo.Button); b.Style != discordgo.LinkButton || b.URL != first.PolicyURL || b.Label != "Política de privacidad" || b.CustomID != "" {
		t.Fatalf("policy button: %+v", b)
	}
	g.Anonymous = false
	if msg := surveyMessage(es, g, "2026-10-23", ana, ""); msg.Embeds[0].Footer.Text != es.T("survey.named") {
		t.Fatalf("named notice: %q", msg.Embeds[0].Footer.Text)
	}

	for code, want := range map[string]string{
		"en": "Friday, October 23", "ca": "divendres, 23 d'octubre", "de": "Freitag, 23. Oktober",
		"fr": "vendredi 23 octobre", "pt-BR": "sexta-feira, 23 de outubro",
	} {
		if got := longDate(i18n.Get(code), time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC)); got != want {
			t.Errorf("%s: got %q, want %q", code, got, want)
		}
	}
}

// /happyx shows in servers and in a DM with the bot; the kudos menu only in servers.
func TestCommandContexts(t *testing.T) {
	c := commands()[0]
	if c.Contexts == nil || len(*c.Contexts) != 2 || (*c.Contexts)[1] != discordgo.InteractionContextBotDM {
		t.Fatalf("/happyx contexts: %v", c.Contexts)
	}
}

func TestKudosMenu(t *testing.T) {
	types := map[discordgo.ApplicationCommandType]bool{}
	for _, c := range commands()[1:] {
		if c.Name != menuKudos || c.Contexts == nil || len(*c.Contexts) != 1 || (*c.Contexts)[0] != discordgo.InteractionContextGuild {
			t.Fatalf("menu command: %+v", c)
		}
		types[c.Type] = true
	}
	if !types[discordgo.UserApplicationCommand] || !types[discordgo.MessageApplicationCommand] {
		t.Fatalf("want Give kudos on users and messages, got %v", types)
	}
	if got := i18n.Get(i18n.Default).T("menu.kudos"); got != menuKudos {
		t.Fatalf("en.json menu.kudos = %q, want %q", got, menuKudos)
	}
	if got := (*localized("menu.kudos"))[discordgo.SpanishES]; got != "Dar kudos" {
		t.Fatalf("Spanish name: %q", got)
	}

	long := &discordgo.User{ID: "200000000000000002", Username: strings.Repeat("b", 32)}
	m := kudosModal(i18n.Get("es"), kudosID{To: long.ID}, long)
	if n := len([]rune(m.Title)); n > 45 {
		t.Fatalf("modal title has %d characters: %q", n, m.Title)
	}
	in := m.Components[0].(discordgo.ActionsRow).Components[0].(discordgo.TextInput)
	if in.Required == nil || !*in.Required || in.MaxLength != kudosMaxLength || in.CustomID != "message" {
		t.Fatalf("modal input: %+v", in)
	}
	if got := kudosModal(i18n.Get("es"), kudosID{}, &discordgo.User{Username: "bea", GlobalName: "Bea"}).Title; got != "Kudos para Bea" {
		t.Fatalf("title: %q", got)
	}

	giver := &discordgo.User{ID: "1"}
	l := i18n.Get("es")
	for _, c := range []struct {
		to       *discordgo.User
		inServer bool
		want     string
	}{
		{&discordgo.User{ID: "2", Bot: true}, true, l.T("kudos.no_bots")},
		{&discordgo.User{ID: "1"}, true, l.T("kudos.no_self")},
		{&discordgo.User{ID: "2"}, false, l.T("kudos.not_in_server", "user", "<@2>")},
		{&discordgo.User{ID: "2"}, true, ""},
	} {
		if got := kudosRefusal(l, giver, c.to, c.inServer); got != c.want {
			t.Errorf("refusal for %+v: %q, want %q", c.to, got, c.want)
		}
	}
}

func TestChangeKeepsTheCommentInView(t *testing.T) {
	es := i18n.Get("es")
	g := api.Guild{DiscordID: "100000000000000001", Name: "Equipo", Anonymous: true}
	id := surveyID{Action: actionMood, GuildID: g.DiscordID, Day: "2026-10-23", Mood: 4}
	answer := &discordgo.Message{Embeds: answeredMessage(es, g, id, "Ana", "Semana intensa\npero buen ambiente").Embeds}
	if got := answeredQuote(answer); got != "> Semana intensa\n> pero buen ambiente" {
		t.Fatalf("quote: %q", got)
	}
	c := changeMessage(es, g, id.Day, surveyRecipient{Name: "Ana"}, "", answeredQuote(answer))
	if d := c.Embeds[0].Description; !strings.HasSuffix(d, "¿Cómo te encuentras hoy?\n> Semana intensa\n> pero buen ambiente") {
		t.Fatalf("change card: %q", d)
	}
	ids := buttonIDs(c.Components)
	if len(c.Components) != 1 || len(ids) != 5 || ids[0].Action != actionRemood {
		t.Fatalf("change card has just the faces: %+v", ids)
	}
	if got := answeredQuote(&discordgo.Message{Embeds: answeredMessage(es, g, id, "Ana", "").Embeds}); got != "" {
		t.Fatalf("no comment, no quote: %q", got)
	}
}

func TestScheduleStartsASentence(t *testing.T) {
	es := i18n.Get("es")
	g := api.Guild{Timezone: "Europe/Madrid", SurveyHour: 9, WorkingDays: []int{1, 2, 3, 4, 5, 6, 7}}
	if got := surveySchedule(es, g); !strings.HasPrefix(got, "Todos los días") && !strings.HasPrefix(got, "Cada día") {
		t.Fatalf("schedule: %q", got)
	}
	g.WorkingDays = []int{1, 3, 5}
	if got := surveySchedule(es, g); got[:1] != strings.ToUpper(got[:1]) {
		t.Fatalf("schedule: %q", got)
	}
}

func TestPausedStatusLeavesOutTheSchedule(t *testing.T) {
	es := i18n.Get("es")
	g := api.Guild{DiscordID: "100000000000000001", Name: "Equipo", Anonymous: true, Timezone: "Europe/Madrid", SurveyHour: 13}
	b := &Bot{now: func() time.Time { return time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC) }}
	got := b.statusMessage(es, g, es.T("status.you_paused"), "", "", true, false, 3, 0).Content
	if !strings.HasPrefix(got, "**Equipo** · Tienes la encuesta pausada.\n") {
		t.Fatalf("paused status: %q", got)
	}
}

func TestSurveySaysWhenNamesStart(t *testing.T) {
	es := i18n.Get("es")
	g := api.Guild{Anonymous: true}
	if got := surveyPrivacy(es, g, "2026-11-16"); got != "🔒 Respuesta anónima" {
		t.Fatalf("anonymous: %q", got)
	}
	// Turned off on Monday: Monday's survey is still anonymous and says from when it won't be.
	g = api.Guild{Anonymous: false, NamedSince: "2026-11-17"}
	if got := surveyPrivacy(es, g, "2026-11-16"); got != "🔒 Respuesta anónima · Con nombre desde el 17 nov" {
		t.Fatalf("the day it was turned off: %q", got)
	}
	if !g.AnonymousOn("2026-11-16") || g.AnonymousOn("2026-11-17") {
		t.Fatal("names start on NamedSince")
	}
	if got := surveyPrivacy(es, g, "2026-11-17"); got != "👁 Con nombre desde el 17 nov: el admin ve quién responde" {
		t.Fatalf("the first named day: %q", got)
	}
	if got := surveyPrivacy(es, g, "2026-11-24"); got != "👁 El admin ve quién responde" {
		t.Fatalf("a week later: %q", got)
	}
	label := noteModal(es, g, surveyID{Action: actionNote, GuildID: "1", Day: "2026-11-16", Mood: 3}).Components[0].(discordgo.ActionsRow).Components[0].(discordgo.TextInput).Label
	if label != "Lo leen los admins, sin tu nombre" {
		t.Fatalf("comment on the last anonymous day: %q", label)
	}
}

func TestWithheldReport(t *testing.T) {
	es := i18n.Get("es")
	g := api.Guild{Name: "Equipo"}
	r := api.Report{From: "2026-11-09", To: "2026-11-13", Anonymous: true, Withheld: true, AnonymityThreshold: 3, Responses: 4, Respondents: 2,
		Days: []api.ReportDay{{Day: "2026-11-09", Responses: 2, Withheld: true}}}
	m := reportMessage(es, g, r)
	if len(m.Files) != 0 || m.Embeds[0].Image != nil {
		t.Fatal("a withheld report has no image")
	}
	want := "**Personas que respondieron:** 2\nNingún día llegó al mínimo de 3 personas. Para que nadie pueda saber quién ha dicho qué, no se muestran medias ni comentarios."
	if d := m.Embeds[0].Description; d != want {
		t.Fatalf("withheld report: %q", d)
	}
}

func TestAnonymousCommentsHaveNoDayOrMood(t *testing.T) {
	es := i18n.Get("es")
	got := comments(es, []api.ReportMsg{
		{Message: "Muchas reuniones"},
		{Day: "2026-11-10", Mood: 4, Message: "Bien", Username: "ana.garcia_corp", DisplayName: "Ana", DiscordID: "1"},
	})
	if !strings.Contains(got, "> Muchas reuniones\n") || strings.Contains(got, "> 🙂 Muchas") {
		t.Fatalf("anonymous comment: %q", got)
	}
	if !strings.Contains(got, "\n> 🙂 Bien\n-# ma 10 nov · Ana") {
		t.Fatalf("named comment: %q", got)
	}
}

func TestMinPeopleOptions(t *testing.T) {
	es := i18n.Get("es")
	opts := minPeopleOptions(es, 3)
	if opts[0].Label != "Resultados aunque responda 1 persona" || opts[0].Description != "Se puede saber quién respondió qué" ||
		opts[1].Label != "Resultados con al menos 2 personas al día" || opts[1].Description != "Se puede saber quién respondió qué" {
		t.Fatalf("below 3, the risk is said: %+v", opts[:2])
	}
	if opts[2].Label != "Resultados con al menos 3 personas al día" || !opts[2].Default || opts[2].Description != "Para equipos pequeños" {
		t.Fatalf("the default: %+v", opts[2])
	}
	if opts := minPeopleOptions(es, 7); len(opts) != 9 || opts[6].Value != "7" || !opts[6].Default {
		t.Fatalf("a threshold set elsewhere is offered: %+v", opts)
	}
	for _, v := range []string{"5", "1"} {
		p, _, save, ok := setupPatch(setupID{Action: setupMinPeople, Page: "1"}, []string{v})
		if !ok || !save || p.AnonymityThreshold == nil || strconv.Itoa(*p.AnonymityThreshold) != v {
			t.Fatalf("choosing %s: %+v %v %v", v, p, save, ok)
		}
	}
	if _, _, _, ok := setupPatch(setupID{Action: setupMinPeople, Page: "1"}, []string{"0"}); ok {
		t.Fatal("0 is below the minimum")
	}
}

// Members are told their answer is anonymous at any minimum, since their name is never shown; at 1
// the options say that each day's mood and comments show. Only the admins' texts warn that a low
// minimum can point to whoever answered. An older API that sends no threshold means the default.
func TestLowThresholdStaysAnonymousForMembers(t *testing.T) {
	es := i18n.Get("es")
	g := api.Guild{Name: "Equipo", Anonymous: true, AdminDiscordID: "1"}
	if g.Threshold() != 3 || surveyPrivacy(es, g, "2026-11-16") != "🔒 Respuesta anónima" {
		t.Fatalf("default: %d %q", g.Threshold(), surveyPrivacy(es, g, "2026-11-16"))
	}
	for _, k := range []int{1, 2} {
		g.AnonymityThreshold = k
		if got := surveyPrivacy(es, g, "2026-11-16"); got != "🔒 Respuesta anónima" {
			t.Fatalf("survey footer at %d: %q", k, got)
		}
		if got := privacyLine(es, g, "2026-11-16"); !strings.HasPrefix(got, "🔒 Anónima") || !strings.HasSuffix(got, "Nunca ven tu nombre.") {
			t.Fatalf("options at %d: %q", k, got)
		}
		intro := fmt.Sprint(introComponents(es, g, "todo el servidor", "alex", "/happyx pausar"))
		if !strings.Contains(intro, "🔒 Es anónimo.") || strings.Contains(intro, "al menos") || strings.Contains(intro, "quién ha respondido") {
			t.Fatalf("intro at %d should be anonymous and not name the minimum: %s", k, intro)
		}
		kk := k
		if got := configSaved(es, g, api.GuildPatch{AnonymityThreshold: &kk}, 3); !strings.Contains(got, "La encuesta sigue diciendo al equipo que es anónima") {
			t.Fatalf("config at %d warns the admin: %q", k, got)
		}
	}
	g.AnonymityThreshold = 1
	if got := privacyLine(es, g, "2026-11-16"); !strings.Contains(got, "aunque respondas solo tú") {
		t.Fatalf("options at 1: %q", got)
	}
	g.AnonymityThreshold = 2
	if got := privacyLine(es, g, "2026-11-16"); !strings.Contains(got, "al menos 2 personas") {
		t.Fatalf("options at 2: %q", got)
	}
}

// Withheld days count only in the answers: the bars are out of the answers the API counted.
func TestTextSummaryLeavesWithheldDaysOut(t *testing.T) {
	es := i18n.Get("es")
	r := api.Report{Responses: 5, Respondents: 3, Average: 4, Distribution: map[string]int{"4": 2, "5": 2}}
	if r.Counted() != 4 {
		t.Fatalf("counted = %d, want 4", r.Counted())
	}
	if got := textSummary(es, r, reportOptions{}); !strings.Contains(got, "🙂 "+bar(2, 4)+" 2") {
		t.Fatalf("bars should be out of the counted answers: %q", got)
	}
}

func TestReportNamesWithheldDays(t *testing.T) {
	es := i18n.Get("es")
	r := api.Report{Responses: 10, Respondents: 4, Average: 4, AnonymityThreshold: 3, Distribution: map[string]int{"4": 8},
		Days: []api.ReportDay{{Day: "2026-10-19", Responses: 8, Average: 4}, {Day: "2026-10-20", Responses: 2, Withheld: true}}}
	if got := summary(es, r, reportOptions{}); !strings.HasSuffix(got, "\n-# Sin contar ma 20 oct en la media, la distribución ni los comentarios: respondieron menos de 3 personas.") {
		t.Fatalf("summary: %q", got)
	}
	// After lowering the threshold, a day judged by the old one says so.
	r.Days = append(r.Days, api.ReportDay{Day: "2026-10-21", Responses: 4, Withheld: true, AnonymityThreshold: 5})
	r.Days[1].AnonymityThreshold = 3
	if got := withheldDays(es, r); got != "\n-# Sin contar ma 20 oct en la media, la distribución ni los comentarios: respondieron menos de 3 personas.\n-# Sin contar mi 21 oct en la media, la distribución ni los comentarios: respondieron menos de 5 personas." {
		t.Fatalf("withheld days: %q", got)
	}
}

// Only lowering the minimum says that days already answered keep the old one.
func TestConfigSavedMinPeople(t *testing.T) {
	es := i18n.Get("es")
	note := es.T("config.min_people_lower")
	g := api.Guild{AnonymityThreshold: 3, SurveyHour: 13, ReportFrequency: "weekly", Language: "es"}
	k := 3
	if got := configSaved(es, g, api.GuildPatch{AnonymityThreshold: &k}, 5); !strings.Contains(got, note) {
		t.Fatalf("lowering 5 → 3 should say it: %q", got)
	}
	g.AnonymityThreshold, k = 5, 5
	if got := configSaved(es, g, api.GuildPatch{AnonymityThreshold: &k}, 3); strings.Contains(got, note) {
		t.Fatalf("raising 3 → 5 shouldn't: %q", got)
	}
	if got := configSaved(es, g, api.GuildPatch{AnonymityThreshold: &k}, 0); strings.Contains(got, note) {
		t.Fatalf("an unknown previous minimum shouldn't: %q", got)
	}
}
