package bot

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"algobot/internal/store"
)

func TestParseClockAndMinutes(t *testing.T) {
	hour, minute, err := ParseClock("11:00")
	if err != nil || hour != 11 || minute != 0 {
		t.Fatalf("clock: %d:%d %v", hour, minute, err)
	}
	if _, _, err := ParseClock("25:00"); err == nil {
		t.Fatal("expected invalid clock")
	}
	minutes, err := ParseMinutes("45")
	if err != nil || minutes != 45 {
		t.Fatalf("minutes: %d %v", minutes, err)
	}
	if _, err := ParseMinutes("0"); err == nil {
		t.Fatal("expected invalid duration")
	}
}

func TestPlanWeekendKeepsExclusiveVotersOnTheirDay(t *testing.T) {
	now := time.Date(2026, 11, 20, 18, 0, 0, 0, time.FixedZone("MSK", 3*60*60))
	votes := []ballot{
		dayVote(1, "Анна", optionSaturday),
		dayVote(2, "Борис", optionSaturday),
		dayVote(3, "Вера", optionSunday),
		dayVote(4, "Галя", optionSunday),
		dayVote(5, "Дина", optionResults),
	}
	plan, err := planWeekend(now, 11, 0, 45, votes)
	if err != nil {
		t.Fatal(err)
	}
	if ids(plan, time.Saturday) != "1,2" || ids(plan, time.Sunday) != "3,4" {
		t.Fatalf("days: sat=%s sun=%s", ids(plan, time.Saturday), ids(plan, time.Sunday))
	}
}

func TestPlanWeekendDoesNotSplitAPersonAcrossDays(t *testing.T) {
	now := time.Date(2026, 11, 20, 18, 0, 0, 0, time.FixedZone("MSK", 3*60*60))
	votes := []ballot{
		dayVote(1, "Анна", optionSaturday, optionSunday),
		dayVote(2, "Борис", optionSaturday),
		dayVote(3, "Вера", optionSaturday),
		dayVote(4, "Галя", optionSunday),
	}
	plan, err := planWeekend(now, 11, 0, 45, votes)
	if err != nil {
		t.Fatal(err)
	}
	if ids(plan, time.Saturday) != "2,3" || ids(plan, time.Sunday) != "1,4" {
		t.Fatalf("days: sat=%s sun=%s", ids(plan, time.Saturday), ids(plan, time.Sunday))
	}
	if plan.Days[0].Date.Day() != 21 || plan.Days[1].Date.Day() != 22 {
		t.Fatalf("dates: %+v", plan.Days)
	}
}

func TestPlanWeekendKeepsDualVotersTogether(t *testing.T) {
	now := time.Date(2026, 11, 20, 18, 0, 0, 0, time.UTC)
	votes := []ballot{
		dayVote(1, "Анна", optionSaturday, optionSunday),
		dayVote(2, "Борис", optionSaturday, optionSunday),
	}
	plan, err := planWeekend(now, 11, 0, 45, votes)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Days) != 1 || len(plan.Days[0].People) != 2 {
		t.Fatalf("plan: %+v", plan.Days)
	}
}

func TestPlanWeekendOmitsADayWithOnePerson(t *testing.T) {
	now := time.Date(2026, 11, 20, 18, 0, 0, 0, time.FixedZone("MSK", 3*60*60))
	votes := []ballot{
		dayVote(1, "Анна", optionSaturday),
		dayVote(2, "Борис", optionSaturday),
		dayVote(3, "Вера", optionSunday),
	}
	plan, err := planWeekend(now, 11, 0, 45, votes)
	if err != nil {
		t.Fatal(err)
	}
	if ids(plan, time.Saturday) != "1,2" || ids(plan, time.Sunday) != "" || len(plan.Days) != 1 {
		t.Fatalf("days: sat=%s sun=%s count=%d", ids(plan, time.Saturday), ids(plan, time.Sunday), len(plan.Days))
	}
}

func TestPlanWeekendNeedsTwoPeople(t *testing.T) {
	now := time.Date(2026, 11, 20, 18, 0, 0, 0, time.UTC)
	_, err := planWeekend(now, 11, 0, 45, []ballot{dayVote(1, "Анна", optionSaturday)})
	if !errors.Is(err, errNotEnoughPeople) {
		t.Fatalf("err: %v", err)
	}
}

func TestPlanWeekendRequiresADayVote(t *testing.T) {
	now := time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)
	_, err := planWeekend(now, 11, 0, 45, []ballot{dayVote(4, "Дина", optionResults)})
	if err == nil {
		t.Fatal("expected no day votes")
	}
}

func dayVote(id int64, name string, options ...int) ballot {
	chosen := map[int]struct{}{}
	for _, option := range options {
		chosen[option] = struct{}{}
	}
	return ballot{UserID: id, FirstName: name, Options: chosen}
}

func ids(plan weekendPlan, day time.Weekday) string {
	for _, item := range plan.Days {
		if item.Date.Weekday() != day {
			continue
		}
		parts := make([]string, len(item.People))
		for i, person := range item.People {
			parts[i] = strconv.FormatInt(person.ID, 10)
		}
		return strings.Join(parts, ",")
	}
	return ""
}

func TestVoteStateIgnoresOrderAndNames(t *testing.T) {
	left := voteState([]ballot{
		dayVote(2, "Борис", optionSunday, optionSaturday),
		dayVote(1, "Анна", optionSaturday),
	})
	right := voteState([]ballot{
		dayVote(1, "Вера", optionSaturday),
		dayVote(2, "Галя", optionSaturday, optionSunday),
	})
	if left != right || left != "1=0;2=0,1" {
		t.Fatalf("state: %q vs %q", left, right)
	}
}

func TestResolveDutyRemembersChoiceUntilVotesChange(t *testing.T) {
	pool := []Participant{
		{ID: 2, FirstName: "Борис", Username: "bob"},
		{ID: 3, FirstName: "Вера", Username: "cara"},
	}
	history := []store.DutyAssignment{
		{PollID: "older", UserID: 2, Username: "bob", CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)},
	}
	state := voteState([]ballot{dayVote(2, "Борис", optionSaturday), dayVote(3, "Вера", optionSaturday)})
	stored := &store.DutyAssignment{PollID: "current", UserID: 2, Username: "bob", VoteState: state}
	picked, replaced, err := resolveDuty(pool, state, stored, historyWithoutPoll(append(history, *stored), "current"))
	if err != nil || replaced || picked.ID != 2 || picked.FirstName != "Борис" {
		t.Fatalf("kept: %+v replaced=%t err=%v", picked, replaced, err)
	}

	changed := voteState([]ballot{
		dayVote(3, "Вера", optionSunday),
		dayVote(4, "Галя", optionSunday),
	})
	newPool := dutyPool(weekendPlan{Days: []daySchedule{{People: []Participant{
		{ID: 4, FirstName: "Галя"},
		{ID: 3, FirstName: "Вера"},
	}}}})
	picked, replaced, err = resolveDuty(newPool, changed, stored, history)
	if err != nil || !replaced || picked.ID != 3 {
		t.Fatalf("reselected: %+v replaced=%t err=%v pool=%+v", picked, replaced, err, newPool)
	}

	picked, replaced, err = resolveDuty(newPool, state, stored, history)
	if err != nil || !replaced || picked.ID != 3 {
		t.Fatalf("left the pool: %+v replaced=%t err=%v", picked, replaced, err)
	}
}

func TestSelectDutyRotatesAmongCandidates(t *testing.T) {
	candidates := []Participant{{ID: 2, Username: "bob"}, {ID: 3, Username: "cara"}}
	history := []store.DutyAssignment{
		{UserID: 2, Username: "bob", CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)},
		{UserID: 3, Username: "cara", CreatedAt: time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)},
	}
	picked, err := selectDuty(candidates, history)
	if err != nil {
		t.Fatal(err)
	}
	if picked.ID != 2 {
		t.Fatalf("picked %d", picked.ID)
	}
	if _, err := selectDuty(nil, nil); err == nil {
		t.Fatal("expected empty candidates error")
	}
}

func TestMemberInChat(t *testing.T) {
	if !memberInChat("creator", false) || !memberInChat("administrator", false) || !memberInChat("member", false) {
		t.Fatal("active statuses must stay")
	}
	if !memberInChat("restricted", true) {
		t.Fatal("restricted member must stay")
	}
	if memberInChat("restricted", false) || memberInChat("left", false) || memberInChat("kicked", true) {
		t.Fatal("left, kicked, and restricted non-members must be removed")
	}
}

func TestFilterBallotsDropsPeopleOutsideTheGroup(t *testing.T) {
	votes := []ballot{
		{UserID: 1, Username: "alice", Options: map[int]struct{}{optionSaturday: {}}},
		{UserID: 2, Username: "bob", Options: map[int]struct{}{optionSaturday: {}}},
	}
	got := filterBallots(votes, []Participant{{ID: 2, Username: "bob"}})
	if len(got) != 1 || got[0].UserID != 2 {
		t.Fatalf("ballots: %+v", got)
	}
}

func TestFormatWeekendRotatesPair(t *testing.T) {
	loc := time.FixedZone("MSK", 3*60*60)
	plan := weekendPlan{Days: []daySchedule{{
		Date: time.Date(2026, 11, 22, 0, 0, 0, 0, loc),
		People: []Participant{
			{ID: 1, FirstName: "Вадим"},
			{ID: 2, FirstName: "Мадихан"},
		},
	}}}
	text, entities := formatWeekend(plan, plan.Days[0].People[0], 11, 0, 45)
	want := "Вск 22\n\n11:00 Вадим - Мадихан\n11:45 Мадихан - Вадим\n\nДежурный: Вадим"
	if text != want {
		t.Fatalf("text:\n%s\nwant:\n%s", text, want)
	}
	if len(entities) != 5 {
		t.Fatalf("entities: %+v", entities)
	}
	if entityText(text, entities[0]) != "Вадим" || entities[0].User.ID != 1 {
		t.Fatalf("first mention: %+v %q", entities[0], entityText(text, entities[0]))
	}
	if entityText(text, entities[1]) != "Мадихан" || entities[1].User.ID != 2 {
		t.Fatalf("second mention: %+v %q", entities[1], entityText(text, entities[1]))
	}
	if entityText(text, entities[4]) != "Вадим" || entities[4].User.ID != 1 {
		t.Fatalf("duty mention: %+v %q", entities[4], entityText(text, entities[4]))
	}
}

func TestFormatPollMentionsTagsEveryone(t *testing.T) {
	text, entities := formatPollMentions([]Participant{
		{ID: 1, FirstName: "Вадим"},
		{ID: 2, FirstName: "Мадихан"},
	})
	want := "Голосование: когда проводим алгоритмы?\nВадим Мадихан"
	if text != want {
		t.Fatalf("text:\n%s", text)
	}
	if len(entities) != 2 || entityText(text, entities[0]) != "Вадим" || entityText(text, entities[1]) != "Мадихан" {
		t.Fatalf("entities: %+v", entities)
	}
}

func entityText(text string, entity tgbotapi.MessageEntity) string {
	units := utf16.Encode([]rune(text))
	return string(utf16.Decode(units[entity.Offset : entity.Offset+entity.Length]))
}
