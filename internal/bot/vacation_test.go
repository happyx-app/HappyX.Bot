package bot

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/happyx-app/HappyX.Bot/internal/api"
	"github.com/happyx-app/HappyX.Bot/internal/i18n"
)

func TestParseVacationDate(t *testing.T) {
	nov6 := time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)
	for in, want := range map[string]string{
		"20/12":      "2026-12-20",
		"6/1":        "2027-01-06", // already past this year: next January
		"6/11":       "2026-11-06", // today
		"2/11":       "2026-11-02", // a vacation that already started
		"1/8":        "2027-08-01", // more than 90 days ago: next year
		"20/12/2026": "2026-12-20",
		"20-12-26":   "2026-12-20",
		"20.12.":     "2026-12-20",
		" 20.12 ":    "2026-12-20",
		"2027-01-06": "2027-01-06",
		"29/2/2028":  "2028-02-29",
		"31/2":       "",
		"13/13":      "",
		"tomorrow":   "",
		"":           "",
	} {
		got, ok := parseVacationDate(in, nov6)
		if want == "" {
			if ok {
				t.Errorf("%q: got %s, want an error", in, got.Format(isoDate))
			}
			continue
		}
		if !ok || got.Format(isoDate) != want {
			t.Errorf("%q: got %s %v, want %s", in, got.Format(isoDate), ok, want)
		}
	}
	// The last day without a year comes after the first one.
	from, _ := parseVacationDate("28/12", nov6)
	if to, _ := parseVacationDate("6/1", from); to.Format(isoDate) != "2027-01-06" {
		t.Fatalf("to after from: %s", to.Format(isoDate))
	}
}

func TestVacationStatus(t *testing.T) {
	l := i18n.Get("es")
	vs := []api.Vacation{
		{From: "2026-11-09", To: "2026-11-13", Everywhere: true},
		{From: "2026-12-22", To: "2027-01-06", Guilds: []api.VacationGuild{{DiscordID: fGuild, Name: "Equipo *Lumen*"}}},
	}
	lines, away := vacationStatus(l, vs, time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC))
	want := "\n**Vacaciones:**\n9–13 nov 2026 (todos tus servidores)\n22 dic 2026 – 6 ene 2027 (solo Equipo \\*Lumen\\*)"
	if away || lines != want {
		t.Fatalf("upcoming: %q %v", lines, away)
	}
	if _, away := vacationStatus(l, vs, time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)); !away {
		t.Fatal("last day not counted as away")
	}
	if lines, away := vacationStatus(l, nil, time.Now()); lines != "" || away {
		t.Fatalf("no vacations: %q", lines)
	}
}

// Dates are short, with the year, and the month once when both ends share it.
func TestVacationDates(t *testing.T) {
	es, en := i18n.Get("es"), i18n.Get("en")
	for _, c := range []struct {
		l              *i18n.Locale
		from, to, span string
		dates          string
	}{
		{es, "2027-02-01", "2027-02-05", "1–5 feb 2027", "del 1 al 5 feb 2027"},
		{es, "2026-12-22", "2027-01-06", "22 dic 2026 – 6 ene 2027", "del 22 dic 2026 al 6 ene 2027"},
		{es, "2026-12-09", "2026-12-09", "9 dic 2026", "del 9 dic 2026"},
		{en, "2026-11-30", "2026-12-02", "Nov 30, 2026 – Dec 2, 2026", "from Nov 30, 2026 to Dec 2, 2026"},
		{en, "2027-02-01", "2027-02-05", "Feb 1–5, 2027", "from Feb 1 to 5, 2027"},
	} {
		if got := vacationSpan(c.l, c.from, c.to); got != c.span {
			t.Errorf("span %s %s: %q, want %q", c.from, c.to, got, c.span)
		}
		if got := vacationDates(c.l, c.from, c.to); got != c.dates {
			t.Errorf("dates %s %s: %q, want %q", c.from, c.to, got, c.dates)
		}
	}
}

func TestVacationWhereAndLine(t *testing.T) {
	es := i18n.Get("es")
	two := api.Vacation{From: "2027-02-01", To: "2027-02-05", Note: "Curso_de **formación**",
		Guilds: []api.VacationGuild{{Name: "Equipo Lumen"}, {Name: "Partidas"}}}
	if got := vacationLine(es, two); got != "**1–5 feb 2027** · solo Equipo Lumen y Partidas · «Curso\\_de \\*\\*formación\\*\\*»" {
		t.Errorf("line: %q", got)
	}
	if got := vacationIn(es, two); got != "en **Equipo Lumen** y **Partidas**" {
		t.Errorf("in: %q", got)
	}
	admin := api.Vacation{From: "2026-12-09", To: "2026-12-10", Guilds: []api.VacationGuild{{Name: "Partidas"}}, SetByAdmin: true, SetByName: "alex"}
	if got := vacationLine(es, admin); got != "**9–10 dic 2026** · solo Partidas · te las ha puesto alex" {
		t.Errorf("admin's: %q", got)
	}
	if got := escapeMarkdown("<@123> `x` [a](b)"); got != "\\<@123\\> \\`x\\` \\[a\\]\\(b\\)" {
		t.Errorf("escape: %q", got)
	}
}

func TestVacationForm(t *testing.T) {
	es := i18n.Get("es")
	today := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	in, problem := vacationForm{From: "22/12", To: "6/1", Where: []string{whereAll}, Note: "  ¡Navidad!  "}.input(es, today)
	if problem != "" || !reflect.DeepEqual(in, api.VacationInput{From: "2026-12-22", To: "2027-01-06", Everywhere: true, Note: "¡Navidad!"}) {
		t.Fatalf("everywhere: %+v %q", in, problem)
	}
	in, problem = vacationForm{From: "1/2", To: "5/2", Where: []string{fGuild}}.input(es, today)
	if problem != "" || in.Everywhere || len(in.GuildIDs) != 1 || in.GuildIDs[0] != fGuild {
		t.Fatalf("some servers: %+v %q", in, problem)
	}
	for _, f := range []vacationForm{
		{From: "mañana", To: "6/1"},
		{From: "6/1", To: "1/1"},
		{From: "1/12", To: "1/12", Where: []string{whereAll, fGuild}},
		{From: "1/12", To: "1/12", Note: strings.Repeat("a", maxVacationNote+1)},
	} {
		if _, problem := f.input(es, today); problem == "" {
			t.Errorf("%+v saved", f)
		}
	}
	// What a modal had for a vacation that started: its first day as the API keeps it.
	if in, problem := (vacationForm{From: "2026-11-20", To: "30/11"}).input(es, today); problem != "" || in.From != "2026-11-20" || in.To != "2026-11-30" {
		t.Errorf("started: %+v %q", in, problem)
	}
}

func TestVacID(t *testing.T) {
	for _, id := range []vacID{{Action: vacPick, Origin: originList}, {Action: vacEdit, ID: 42, Origin: originText}, {Action: vacEditModal, ID: 7, Origin: originList}} {
		if got, ok := parseVacID(id.String()); !ok || got != id {
			t.Errorf("%s: %+v %v", id, got, ok)
		}
	}
	for _, s := range []string{"hxv:edit:0:l", "hxv:nope:1:l", "hxv:add:0:x", "hxv:add:-1:l", "hx:add:0:l", "hxv:add:0"} {
		if _, ok := parseVacID(s); ok {
			t.Errorf("%s parsed", s)
		}
	}
}

func TestVacationCommand(t *testing.T) {
	for _, c := range commands() {
		if c.Name != "happyx" {
			continue
		}
		for _, o := range c.Options {
			if o.Name != cmdVacation {
				continue
			}
			if len(o.Options) != 4 || o.Options[2].Name != optWhere || !o.Options[2].Autocomplete || o.Options[3].MaxLength != maxVacationNote {
				t.Fatalf("vacation options: %+v", o.Options)
			}
			for _, opt := range o.Options {
				if opt.Required {
					t.Fatalf("without dates it lists them: %+v", opt)
				}
			}
			return
		}
	}
	t.Fatal("no /happyx vacation")
}

func TestVacationList(t *testing.T) {
	es := i18n.Get("es")
	vs := []api.Vacation{vacByAdmin, vacEverywhere, vacCourse}
	data := vacationListMessage(es, vs, "")
	if !strings.HasPrefix(data.Content, "🌴 **Tus vacaciones**\n**9–10 dic 2026** · solo Partidas del jueves · te las ha puesto alex\n") {
		t.Errorf("list: %q", data.Content)
	}
	menu := data.Components[0].(discordgo.ActionsRow).Components[0].(discordgo.SelectMenu)
	if len(menu.Options) != 3 || menu.Options[1].Value != "2" || menu.Options[1].Description != "todos tus servidores · «¡Navidad en Menorca!»" {
		t.Errorf("menu: %+v", menu.Options)
	}
	add := data.Components[1].(discordgo.ActionsRow).Components[0].(discordgo.Button)
	if add.Disabled || add.Label != "Añadir vacaciones" {
		t.Errorf("add: %+v", add)
	}

	empty := vacationListMessage(es, nil, "")
	if empty.Content != "🌴 No tienes vacaciones programadas." || len(empty.Components) != 1 {
		t.Errorf("empty: %+v", empty)
	}

	var full []api.Vacation
	for n := range api.MaxUpcomingVacations {
		full = append(full, api.Vacation{ID: int64(n + 1), From: "2027-01-01", To: "2027-01-01", Everywhere: true})
	}
	full = append(full, vacByAdmin) // an admin's doesn't count
	data = vacationListMessage(es, full, "")
	if !strings.Contains(data.Content, "Tienes 10 programadas, el máximo") || !data.Components[1].(discordgo.ActionsRow).Components[0].(discordgo.Button).Disabled {
		t.Errorf("at the limit: %q", data.Content)
	}

	// One an admin set can only be removed.
	row := vacationView(es, vacByAdmin).Components[0].(discordgo.ActionsRow).Components
	if len(row) != 2 || row[0].(discordgo.Button).Label != "Quitar" {
		t.Errorf("admin's: %+v", row)
	}
	if row := vacationView(es, vacCourse).Components[0].(discordgo.ActionsRow).Components; len(row) != 3 {
		t.Errorf("own: %+v", row)
	}
}

func TestVacationModal(t *testing.T) {
	es := i18n.Get("es")
	guilds := []api.UserGuild{{Guild: api.Guild{DiscordID: fGuild, Name: "Equipo Lumen"}}, {Guild: api.Guild{DiscordID: "100000000000000002", Name: "Partidas"}}}
	m := vacationModal(es, guilds, vacationForm{}, nil, false, originList)
	if m.Title != "Añadir vacaciones" || len(m.Components) != 4 || m.CustomID != "hxv:addm:0:l" {
		t.Fatalf("add: %+v", m)
	}
	where := m.Components[2].(discordgo.Label).Component.(discordgo.SelectMenu)
	if len(where.Options) != 3 || !where.Options[0].Default || where.Options[1].Default || where.MaxValues != 3 {
		t.Errorf("where, every server by default: %+v", where)
	}
	if one := vacationModal(es, guilds[:1], vacationForm{}, nil, false, originList); len(one.Components) != 3 {
		t.Errorf("with one server there is nothing to pick: %+v", one.Components)
	}
	m = vacationModal(es, guilds, vacationForm{From: "1/2/2027", To: "5/2/2027", Where: whereOf(vacCourse), Note: vacCourse.Note}, &vacCourse, false, originText)
	if m.Title != "Cambiar vacaciones" || m.CustomID != "hxv:editm:3:t" {
		t.Errorf("change: %+v", m)
	}
	if w := m.Components[2].(discordgo.Label).Component.(discordgo.SelectMenu); w.Options[0].Default || !w.Options[1].Default {
		t.Errorf("its servers picked: %+v", w.Options)
	}
	m = vacationModal(es, guilds, vacationForm{To: "6/1/2027", Note: "x"}, &vacCourse, true, originList)
	if len(m.Components) != 2 {
		t.Fatalf("started: only the last day and the note: %+v", m.Components)
	}
	last := m.Components[0].(discordgo.Label)
	if last.Description != "Empezaron el 1 feb 2027, en Equipo Demo. El primer día no se puede cambiar." {
		t.Errorf("started hint: %q", last.Description)
	}
	if note := m.Components[1].(discordgo.Label); note.Description != "Solo la ven los admins de Equipo Demo" {
		t.Errorf("note hint names its servers: %q", note.Description)
	}
}

// The modal's answer, as Discord sends it: labels around the inputs.
func TestVacationModalValues(t *testing.T) {
	raw := `{"custom_id":"hxv:addm:0:l","components":[
		{"type":18,"component":{"type":4,"custom_id":"from","value":"1/2"}},
		{"type":18,"component":{"type":4,"custom_id":"to","value":"5/2"}},
		{"type":18,"component":{"type":3,"custom_id":"where","values":["` + fGuild + `"]}},
		{"type":18,"component":{"type":4,"custom_id":"note","value":"Curso"}}]}`
	var data discordgo.ModalSubmitInteractionData
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		t.Fatal(err)
	}
	if modalValue(data, optFrom) != "1/2" || modalValue(data, optNote) != "Curso" || !slices.Equal(modalValues(data, optWhere), []string{fGuild}) {
		t.Errorf("values: %+v", data)
	}
	if modalValues(data, "nope") != nil {
		t.Error("a field it doesn't have")
	}
}

// Saving answers by where the modal came from, and a clash offers to fix it or change the other.
func TestSaveVacation(t *testing.T) {
	var posted api.VacationInput
	var responses []map[string]any
	clash := false
	f := &fake{h: map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/users/" + fUser + "/vacations": func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&posted)
			if clash {
				w.WriteHeader(http.StatusConflict)
				io.WriteString(w, `{"error":"overlaps another vacation","overlaps":{"id":2,"from":"2026-12-22","to":"2027-01-06","everywhere":true,"guilds":[]}}`)
				return
			}
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"id":5,"from":"2027-02-01","to":"2027-02-05","everywhere":false,"guilds":[{"discord_guild_id":"`+fGuild+`","name":"Equipo Lumen"}],"note":"Curso"}`)
		},
		"GET /v1/users/" + fUser + "/vacations":   reply(`[]`),
		"PUT /v1/users/" + fUser + "/vacations/2": reply(`{"id":2,"from":"2026-12-22","to":"2027-01-03","everywhere":true,"guilds":[]}`),
		"POST /interactions/1/tok/callback": func(w http.ResponseWriter, r *http.Request) {
			var resp map[string]any
			_ = json.NewDecoder(r.Body).Decode(&resp)
			responses = append(responses, resp)
		},
	}}
	b := fakeBot(t, f, time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC))
	old := discordgo.EndpointInteractionResponse
	t.Cleanup(func() { discordgo.EndpointInteractionResponse = old })
	base := strings.TrimSuffix(discordgo.EndpointChannels, "/discord/channels/")
	discordgo.EndpointInteractionResponse = func(id, token string) string { return base + "/interactions/" + id + "/" + token + "/callback" }
	i := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{ID: "1", AppID: "app", Token: "tok", Locale: "es-ES",
		User: &discordgo.User{ID: fUser, Username: "ana"}}}
	user := i.User
	es := i18n.Get("es")
	form := vacationForm{From: "1/2", To: "5/2", Where: []string{fGuild}, Note: "Curso"}

	b.saveVacation(context.Background(), i, es, user, form, 0, originList)
	if posted.From != "2027-02-01" || posted.Everywhere || posted.Note != "Curso" {
		t.Errorf("posted: %+v", posted)
	}
	got, _ := json.Marshal(responses[0])
	if responses[0]["type"] != float64(discordgo.InteractionResponseUpdateMessage) ||
		!strings.Contains(string(got), "🌴 Vacaciones del 1 al 5 feb 2027 en **Equipo Lumen**: esos días no te llegará la encuesta ni «¿Quién es quién?».") {
		t.Errorf("from the list it shows the list again: %s", got)
	}

	clash = true
	b.saveVacation(context.Background(), i, es, user, form, 0, originList)
	got, _ = json.Marshal(responses[1])
	if responses[1]["type"] != float64(discordgo.InteractionResponseChannelMessageWithSource) ||
		!strings.Contains(string(got), "No se han guardado: se solapan con tus vacaciones del 22 dic 2026 al 6 ene 2027 (todos tus servidores).") ||
		!strings.Contains(string(got), "hxv:fix:0:l") || !strings.Contains(string(got), "hxv:edit:2:l") || !strings.Contains(string(got), "Cambiar las del 22 dic") {
		t.Errorf("clash: %s", got)
	}
	if d, ok := b.draft(fUser, 0); !ok || d.form.Note != "Curso" {
		t.Errorf("what was typed is kept to fix it: %+v", d)
	}

	// Changing the one it clashed with, from the list, offers to go back to the new one.
	b.saveVacation(context.Background(), i, es, user, vacationForm{From: "22/12/2026", To: "3/1/2027", Where: []string{whereAll}}, 2, originList)
	got, _ = json.Marshal(responses[2])
	if !strings.Contains(string(got), "hxv:fix:0:l") || !strings.Contains(string(got), "Corregir las nuevas") {
		t.Errorf("back to the new one: %s", got)
	}
	if _, ok := b.draft(fUser, 0); !ok {
		t.Error("the new one's draft is kept")
	}
	responses = responses[:2]

	// Days already in the one it clashes with: nothing to fix.
	b.saveVacation(context.Background(), i, es, user, vacationForm{From: "2/1", To: "4/1", Where: []string{whereAll}}, 0, "")
	got, _ = json.Marshal(responses[2])
	if !strings.Contains(string(got), "Esos días ya están en tus vacaciones del 22 dic 2026 al 6 ene 2027 (todos tus servidores). No hace falta añadirlos.") || strings.Contains(string(got), "hxv:") {
		t.Errorf("inside another: %s", got)
	}
}

// Discord refuses a modal whose texts are too long, in any language.
func TestVacationModalFits(t *testing.T) {
	guilds := []api.UserGuild{{Guild: api.Guild{DiscordID: fGuild, Name: "Equipo Lumen"}}, {Guild: api.Guild{DiscordID: "100000000000000002", Name: "Partidas"}}}
	for _, code := range i18n.Codes() {
		l := i18n.Get(code)
		for _, m := range []*discordgo.InteractionResponseData{
			vacationModal(l, guilds, vacationForm{}, nil, false, originList),
			vacationModal(l, guilds, vacationForm{}, &vacEverywhere, true, originList),
		} {
			if n := utf8.RuneCountInString(m.Title); n > 45 {
				t.Errorf("%s: title %q", code, m.Title)
			}
			for _, c := range m.Components {
				lb := c.(discordgo.Label)
				if utf8.RuneCountInString(lb.Label) > 45 || utf8.RuneCountInString(lb.Description) > 100 {
					t.Errorf("%s: field %q / %q", code, lb.Label, lb.Description)
				}
				if s, ok := lb.Component.(discordgo.SelectMenu); ok {
					for _, o := range s.Options {
						if utf8.RuneCountInString(o.Label) > 100 || utf8.RuneCountInString(o.Description) > 100 {
							t.Errorf("%s: option %+v", code, o)
						}
					}
				}
			}
		}
		for _, k := range []string{"vacation.fix", "vacation.fix_new", "vacation.add", "vacation.change", "vacation.remove", "vacation.back"} {
			if utf8.RuneCountInString(l.T(k)) > 80 {
				t.Errorf("%s: %s too long for a button", code, k)
			}
		}
		if utf8.RuneCountInString(l.T("vacation.pick")) > 150 {
			t.Errorf("%s: menu placeholder", code)
		}
	}
}
