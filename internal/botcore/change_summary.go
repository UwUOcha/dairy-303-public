package botcore

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/UwUOcha/dairy-303-public/internal/api"
	"github.com/UwUOcha/dairy-303-public/internal/schedule"
)

// PersonalChangeMessage возвращает пустой текст, если видимое расписание
// подгруппы не изменилось, в том числе после отката правки до доставки.
//
// Та же сводка собирается и для преподавателя (r.Teacher): у него вместо
// подгруппы — группы каждой пары, а вместо списка правок группы — его день.
func PersonalChangeMessage(r api.ChangeSummaryResponse) (string, *Keyboard) {
	teacher := r.Teacher != nil
	more, open := "в подробностях", "подробности"
	if teacher {
		more, open = "в расписании дня", "расписание"
	}
	var blocks []string
	var dates []string
	// Правки считаются по всем дням сразу: перенос на другой день — одна
	// правка, а не отмена в одном дне и добавление в другом.
	var allBefore, allAfter []schedule.Lesson
	for _, d := range r.Days {
		for _, it := range d.Before.Items {
			allBefore = append(allBefore, it.Lesson)
		}
		for _, it := range d.After.Items {
			allAfter = append(allAfter, it.Lesson)
		}
	}
	changes := schedule.Diff(allBefore, allAfter)
	for _, d := range r.Days {
		lines := personalDayChanges(d, changes)
		if len(lines) == 0 {
			continue
		}
		dates = append(dates, d.Date)
		block := "<b>" + esc(dateHeader(d.Date, r.Today)) + "</b>\n"
		shownLines := 0
		for _, line := range lines[:min(len(lines), 6)] {
			rendered := "• " + esc(clampRunes(line, 350)) + "\n"
			if len([]rune(block+rendered)) > 2400 {
				break
			}
			block += rendered
			shownLines++
		}
		if len(lines) > shownLines {
			block += fmt.Sprintf("Ещё правок: %d — %s.\n", len(lines)-shownLines, more)
		}
		blocks = append(blocks, block)
	}
	if len(blocks) == 0 {
		return "", nil
	}
	head := "📌 <b>Изменения в твоём расписании</b>"
	if teacher {
		// Без «твоём»: преподавателю бот не тыкает (см. onboardingText).
		head = "📌 <b>Изменения в расписании</b>"
	}
	text := head + "\n<i>" + esc(groupLine(r.Context)) + "</i>\n\n"
	// Не раздуваем сообщение на перезаливке месяца: подробности доступны кнопкой.
	shown := 0
	for _, block := range blocks {
		if len([]rune(text+block)) > 3000 {
			break
		}
		text += block + "\n"
		shown++
	}
	if shown < len(blocks) {
		text += fmt.Sprintf("Есть ещё изменения: дней %d. Открой %s.\n", len(blocks)-shown, open)
	}
	if teacher {
		text = strings.TrimSpace(text) + "\n\n" + teacherChangeNote
		// Списка правок по дням у преподавателя нет — он собирается по
		// группе. День и неделя показывают всё как есть сейчас.
		return strings.TrimSpace(text), &Keyboard{Rows: [][]Button{
			{{Label: "📅 Открыть день", Data: cb(cbDay, dates[0])}, {Label: MenuWeek, Data: cb(cbWeek, dates[0])}},
			{{Label: "🔕 Не сообщать о правках", Data: cb(cbChangesSet, changesOff)}},
		}}
	}
	group := strconv.FormatInt(r.Group.ID, 10)
	kb := &Keyboard{Rows: [][]Button{
		{{Label: "📅 Открыть день", Data: cb(cbDay, dates[0], group)}, {Label: "🔍 Все изменения", Data: cb(cbChanges, group)}},
		{{Label: "🔕 Не сообщать о правках", Data: cb(cbChangesSet, changesOff)}},
	}}
	return strings.TrimSpace(text), kb
}

// personalDayChanges рассказывает о правках дня d словами. Что считать
// правкой, решил schedule.Diff; здесь — только как о ней сказать. Отменённая
// и перенесённая пара значится в дне, где стояла, добавленная — в новом.
func personalDayChanges(d api.ChangeDayResponse, changes []schedule.Change) []string {
	teacher := d.Teacher != nil
	var was, added []schedule.Change
	for _, c := range changes {
		switch {
		case c.Before != nil && c.Before.Date == d.Date:
			was = append(was, c)
		case c.Kind == schedule.ChangeAdded && c.After.Date == d.Date:
			added = append(added, c)
		}
	}
	// В порядке дня до правки, как человек его помнит.
	sort.SliceStable(was, func(i, j int) bool {
		a, b := was[i].Before, was[j].Before
		return a.MinuteFrom < b.MinuteFrom || (a.MinuteFrom == b.MinuteFrom && a.ID < b.ID)
	})
	var lines []string
	for _, c := range was {
		it, other := schedule.Item{Lesson: *c.Before}, schedule.Item{}
		label := orDash(it.Discipline, "Пара") + " в " + startTime(it)
		// Преподавателю важно, у кого пара, а не поток это или подгруппа.
		note := audienceNote(it.Lesson, viewerSubgroup(d.Context))
		if teacher {
			note = lessonGroups(it.Lesson)
		}
		if note != "" {
			label += " (" + note + ")"
		}
		if c.Kind == schedule.ChangeRemoved {
			lines = append(lines, label+" — отменена.")
			continue
		}
		other.Lesson = *c.After
		var fields []string
		if other.Date != it.Date {
			fields = append(fields, "перенесена на "+dateHeader(other.Date, d.Today)+" в "+startTime(other))
		}
		add := func(name, a, b string) {
			if a != b {
				fields = append(fields, name+": "+orDash(a, "не указано")+" → "+orDash(b, "не указано"))
			}
		}
		add("время", lessonTime(it), lessonTime(other))
		add("предмет", it.Discipline, other.Discipline)
		add("аудитория", it.Classroom, other.Classroom)
		add("тип занятия", it.ClassType, other.ClassType)
		staff := func(v []string) string {
			v = append([]string(nil), v...)
			sort.Strings(v)
			return strings.Join(v, ", ")
		}
		add("преподаватель", staff(it.Staff), staff(other.Staff))
		mode := func(it schedule.Item) string {
			if m := marks(it.Lesson); m != "" {
				return m
			}
			return "очно"
		}
		add("формат", mode(it), mode(other))
		add("примечание", it.Comments, other.Comments)
		add("для кого", audienceNote(it.Lesson, viewerSubgroup(d.Context)), audienceNote(other.Lesson, viewerSubgroup(d.Context)))
		if teacher {
			add("группы", lessonGroups(it.Lesson), lessonGroups(other.Lesson))
		}
		if len(fields) > 0 {
			lines = append(lines, label+" — "+strings.Join(fields, "; ")+".")
		}
	}
	for _, c := range added {
		it := schedule.Item{Lesson: *c.After}
		line := orDash(it.Discipline, "Пара") + " — добавлена в " + startTime(it)
		if it.Classroom != "" {
			line += ", " + it.Classroom
		}
		if g := lessonGroups(it.Lesson); teacher && g != "" {
			line += ", " + g
		}
		if m := marks(it.Lesson); m != "" {
			line += ", " + m
		}
		lines = append(lines, line+".")
	}
	before, after := realItems(d.Before), realItems(d.After)
	if len(lines) > 0 && len(before) > 0 {
		if len(after) == 0 {
			lines = append(lines, "В этот день занятий больше нет.")
		} else if before[0].MinuteFrom != after[0].MinuteFrom {
			lines = append(lines, "Начало дня теперь в "+startTime(after[0])+".")
		}
	}
	return lines
}

func realItems(d schedule.Day) []schedule.Item {
	var out []schedule.Item
	for _, it := range d.Items {
		if it.Real() {
			out = append(out, it)
		}
	}
	return out
}
