package schedule

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
)

// Правка расписания — чем одно занятие отличается в двух версиях. Её читают и
// бот (личная сводка о правке), и сайт (история версий недели), поэтому что
// считать правкой, решается здесь один раз, а они только рассказывают о ней
// своими словами.

// ChangeKind — вид правки.
type ChangeKind string

const (
	ChangeAdded   ChangeKind = "added"
	ChangeRemoved ChangeKind = "removed"
	// ChangeMoved — у занятия сменились дата или время.
	ChangeMoved ChangeKind = "moved"
	// ChangeUpdated — дата и время прежние, поменялось остальное.
	ChangeUpdated ChangeKind = "updated"
)

// Change — правка одного занятия.
type Change struct {
	Kind ChangeKind `json:"kind"`
	// Before — занятие до правки; нет у добавленного.
	Before *Lesson `json:"before"`
	// After — занятие после правки; нет у отменённого.
	After *Lesson `json:"after"`
	// Fields — изменившиеся поля по именам из JSON занятия; только у moved и
	// updated.
	Fields []string `json:"fields"`
}

// changeFields — что сравнивается, в нормализованном виде: пробелы по краям и
// внутри строк, как и порядок преподавателей, правкой не считаются.
//
// Темы здесь нет: вуз проставляет её задним числом, и для студента это не
// правка расписания. Нет и слота сетки (time_id): его смена при прежнем
// времени — служебная перенумерация.
var changeFields = []struct {
	name  string
	value func(Lesson) string
}{
	{"date", func(l Lesson) string { return l.Date }},
	{"minute_from", func(l Lesson) string { return strconv.Itoa(l.MinuteFrom) }},
	{"minute_to", func(l Lesson) string { return strconv.Itoa(l.MinuteTo) }},
	{"discipline", func(l Lesson) string { return clean(l.Discipline) }},
	{"class_type", func(l Lesson) string { return clean(l.ClassType) }},
	{"classroom", func(l Lesson) string { return clean(l.Classroom) }},
	{"staff", func(l Lesson) string { return cleanSet(l.Staff) }},
	{"audience", func(l Lesson) string { return strconv.Itoa(int(l.Audience)) }},
	{"subgroup_id", func(l Lesson) string { return strconv.FormatInt(l.SubgroupID, 10) }},
	{"audience_label", func(l Lesson) string { return clean(l.AudienceLabel) }},
	{"flags", func(l Lesson) string { return strconv.FormatUint(uint64(l.Flags), 10) }},
	{"comments", func(l Lesson) string { return clean(l.Comments) }},
	// Группы заполнены только у пар преподавателя: ему важно, у кого пара.
	{"groups", func(l Lesson) string {
		names := make([]string, 0, len(l.Groups))
		for _, g := range l.Groups {
			names = append(names, clean(g.Name))
		}
		return cleanSet(names)
	}},
}

// timing — поля, смена которых делает правку переносом.
var timing = map[string]bool{"date": true, "minute_from": true, "minute_to": true}

// Diff сравнивает две версии занятий и отдаёт правки, отсортированные по
// дате и времени занятия после правки (у отменённого — до неё).
//
// Сравниваются только настоящие занятия (см. Lesson.Real): окно, ставшее
// парой, — добавленная пара. Одно занятие — это один id, поэтому перенос на
// другой день остаётся одной правкой, если обе версии переданы целиком.
// Источник иногда пересоздаёт запись с новым id, ничего не меняя; такие пары
// совпадают по всем полям и правкой не считаются. Похожие, но разные пары
// никогда не склеиваются догадкой.
func Diff(before, after []Lesson) []Change {
	old, fresh := realByID(before), realByID(after)
	var out []Change
	for i := range old {
		a := old[i]
		j := slices.IndexFunc(fresh, func(b *Lesson) bool { return b.ID == a.ID })
		if j < 0 {
			continue
		}
		b := fresh[j]
		old[i], fresh = nil, slices.Delete(fresh, j, j+1)
		if fields := changedFields(*a, *b); len(fields) > 0 {
			kind := ChangeUpdated
			if slices.ContainsFunc(fields, func(f string) bool { return timing[f] }) {
				kind = ChangeMoved
			}
			out = append(out, Change{Kind: kind, Before: a, After: b, Fields: fields})
		}
	}
	old = slices.DeleteFunc(old, func(a *Lesson) bool { return a == nil })
	for i, a := range old {
		j := slices.IndexFunc(fresh, func(b *Lesson) bool { return len(changedFields(*a, *b)) == 0 })
		if j >= 0 {
			old[i], fresh = nil, slices.Delete(fresh, j, j+1)
		}
	}
	for _, a := range old {
		if a != nil {
			out = append(out, Change{Kind: ChangeRemoved, Before: a})
		}
	}
	for _, b := range fresh {
		out = append(out, Change{Kind: ChangeAdded, After: b})
	}
	slices.SortStableFunc(out, func(x, y Change) int {
		a, b := x.lesson(), y.lesson()
		return cmp.Or(strings.Compare(a.Date, b.Date), cmp.Compare(a.MinuteFrom, b.MinuteFrom), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// lesson — занятие, по которому правка стоит в расписании: после правки, а у
// отменённого — до неё.
func (c Change) lesson() *Lesson {
	if c.After != nil {
		return c.After
	}
	return c.Before
}

// realByID — копии настоящих занятий; повтор id берётся первым.
func realByID(ls []Lesson) []*Lesson {
	out := make([]*Lesson, 0, len(ls))
	seen := make(map[int64]bool, len(ls))
	for _, l := range ls {
		if !l.Real() || seen[l.ID] {
			continue
		}
		seen[l.ID] = true
		out = append(out, &l)
	}
	return out
}

func changedFields(a, b Lesson) []string {
	var out []string
	for _, f := range changeFields {
		if f.value(a) != f.value(b) {
			out = append(out, f.name)
		}
	}
	return out
}

func clean(s string) string { return strings.Join(strings.Fields(s), " ") }

// cleanSet — множество строк без пустых и повторов в одном порядке.
func cleanSet(v []string) string {
	out := make([]string, 0, len(v))
	for _, s := range v {
		if s = clean(s); s != "" {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return strings.Join(slices.Compact(out), "\x1f")
}
