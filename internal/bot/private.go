package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

const privateHelp = "Команды администратора привязанной группы\n/stats — сводка\n/stats ГГГГ-ММ-ДД — неделя с указанной датой\n/sandbox — личный черновик расписания."
const sandboxHelp = "/sandbox пусто — очистить черновик\n/sandbox копия — взять голоса последнего опроса\n/sandbox сб Аня — добавить или изменить голос (сб, вс или оба)\n/sandbox убрать Аня — удалить голос"

func (a *App) handlePrivate(ctx context.Context, m *tgbotapi.Message, command string) error {
	dest := m.Chat.ID
	switch command {
	case "start", "help":
		return a.send(dest, privateHelp)
	case "stats", "sandbox":
	default:
		return nil
	}
	group, err := a.store.ChatID(ctx)
	if err != nil {
		return err
	}
	if group == 0 {
		return a.send(dest, "Сначала привяжите группу командой /chat_id в группе.")
	}
	if m.From == nil || m.From.ID != dest {
		return nil
	}
	member, err := a.api.GetChatMember(tgbotapi.GetChatMemberConfig{ChatConfigWithUser: tgbotapi.ChatConfigWithUser{ChatID: group, UserID: m.From.ID}})
	if err != nil {
		return a.send(dest, "Не удалось проверить права в группе. Попробуйте позже.")
	}
	if member.Status != "creator" && member.Status != "administrator" {
		return a.send(dest, "Эта команда доступна администраторам привязанной группы.")
	}
	args := strings.Fields(m.Text)[1:]
	if command == "stats" {
		return a.stats(ctx, group, dest, args)
	}
	return a.sandbox(ctx, group, dest, args)
}

type draft struct {
	PollID string
	Votes  []ballot
}

func (a *App) sandbox(ctx context.Context, group, admin int64, args []string) error {
	raw, err := a.store.Draft(ctx, group, admin)
	if err != nil {
		return err
	}
	var d draft
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			return err
		}
	}
	if len(args) > 0 {
		switch strings.ToLower(args[0]) {
		case "пусто", "копия":
			if len(args) != 1 {
				return a.send(admin, sandboxHelp)
			}
			d = draft{}
			if strings.EqualFold(args[0], "копия") {
				poll, found, err := a.store.LatestPoll(ctx, group)
				if err != nil {
					return err
				}
				if !found {
					return a.send(admin, "В группе пока нет опросов. "+sandboxHelp)
				}
				votes, err := a.store.ListVotes(ctx, poll.ID)
				if err != nil {
					return err
				}
				members, err := a.groupMembers(ctx, group, false)
				if err != nil {
					return err
				}
				d = draft{poll.ID, filterBallots(ballotsFromVotes(votes), members)}
			}
		default:
			if len(args) < 2 {
				return a.send(admin, sandboxHelp)
			}
			if msg := d.edit(strings.ToLower(args[0]), strings.Join(args[1:], " ")); msg != "" {
				return a.send(admin, msg)
			}
		}
		payload, err := json.Marshal(d)
		if err != nil {
			return err
		}
		if err := a.store.SaveDraft(ctx, group, admin, string(payload)); err != nil {
			return err
		}
	}
	var b strings.Builder
	b.WriteString("Личная песочница\n")
	for _, v := range d.Votes {
		s, u := dayChoice(v.Options)
		label := "результаты"
		switch {
		case s && u:
			label = "оба дня"
		case s:
			label = "суббота"
		case u:
			label = "воскресенье"
		}
		fmt.Fprintf(&b, "%s — %s\n", draftName(v), label)
	}
	if len(d.Votes) > 0 {
		result, _, err := a.simulate(ctx, group, d.PollID, d.Votes, nil, time.Now().In(a.loc))
		if err != nil {
			return err
		}
		b.WriteString("\n" + result.Text + "\n")
	}
	b.WriteString("\n" + sandboxHelp)
	return a.sendLines(admin, b.String())
}

func draftName(v ballot) string {
	if v.UserID > 0 && v.Username != "" {
		return "@" + v.Username
	}
	if v.UserID > 0 {
		return strconv.FormatInt(v.UserID, 10)
	}
	return v.FirstName
}

func (d *draft) edit(action, name string) string {
	options := map[string]string{"сб": "0", "вс": "1", "оба": "0,1"}
	raw, ok := options[action]
	if !ok && action != "убрать" {
		return sandboxHelp
	}
	if len([]rune(name)) > 64 {
		return "Для имени доступно до 64 символов."
	}
	i := slices.IndexFunc(d.Votes, func(v ballot) bool { return strings.EqualFold(draftName(v), name) })
	if action == "убрать" {
		if i < 0 {
			return "Такого участника в черновике нет."
		}
		d.Votes = slices.Delete(d.Votes, i, i+1)
		return ""
	}
	if i < 0 {
		id := int64(-1)
		for _, v := range d.Votes {
			if v.UserID <= id {
				id = v.UserID - 1
			}
		}
		i = len(d.Votes)
		d.Votes = append(d.Votes, ballot{UserID: id, FirstName: name})
	}
	d.Votes[i].Options = decodeOptions(raw)
	return ""
}

func (a *App) sendLines(chatID int64, body string) error {
	var lines []string
	size := 0
	for _, line := range strings.Split(body, "\n") {
		n := utf16Len(line) + 1
		if size+n > 4000 && len(lines) > 0 {
			if err := a.send(chatID, strings.Join(lines, "\n")); err != nil {
				return err
			}
			lines = nil
			size = 0
		}
		lines = append(lines, line)
		size += n
	}
	return a.send(chatID, strings.Join(lines, "\n"))
}
