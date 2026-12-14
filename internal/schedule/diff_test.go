package schedule

import (
	"slices"
	"testing"
)

func diffLesson(id int64, date string, from int, discipline string) Lesson {
	return Lesson{ID: id, Date: date, MinuteFrom: from, MinuteTo: from + 95, Discipline: discipline,
		Classroom: "101", Staff: []string{"Иванов И.И."}}
}

func TestDiff(t *testing.T) {
	chem := diffLesson(1, "2025-09-15", 510, "Химия")
	type want struct {
		kind   ChangeKind
		id     int64
		fields []string
	}
	tests := []struct {
		name          string
		before, after []Lesson
		want          []want
	}{
		{"без правок", []Lesson{chem}, []Lesson{chem}, nil},
		{"тема — не правка", []Lesson{chem}, []Lesson{with(chem, func(l *Lesson) { l.Topic = "Кислоты" })}, nil},
		{"смена слота при прежнем времени — не правка", []Lesson{chem}, []Lesson{with(chem, func(l *Lesson) { l.TimeID = 7 })}, nil},
		{"пробелы и порядок преподавателей — не правка",
			[]Lesson{with(chem, func(l *Lesson) { l.Staff = []string{"Петров П.П.", "Иванов И.И."} })},
			[]Lesson{with(chem, func(l *Lesson) {
				l.Staff = []string{" Иванов  И.И.", "Петров П.П."}
				l.Classroom = " 101 "
			})}, nil},
		{"смена аудитории", []Lesson{chem}, []Lesson{with(chem, func(l *Lesson) { l.Classroom = "412" })},
			[]want{{ChangeUpdated, 1, []string{"classroom"}}}},
		{"перенос на другой день — одна правка", []Lesson{chem}, []Lesson{with(chem, func(l *Lesson) { l.Date = "2025-09-17" })},
			[]want{{ChangeMoved, 1, []string{"date"}}}},
		{"отмена и добавление", []Lesson{chem}, []Lesson{diffLesson(2, "2025-09-15", 625, "Физика")},
			[]want{{ChangeRemoved, 1, nil}, {ChangeAdded, 2, nil}}},
		{"пересозданная с новым id та же пара — не правка", []Lesson{chem}, []Lesson{with(chem, func(l *Lesson) { l.ID = 99 })}, nil},
		{"окно, ставшее парой, — добавленная пара",
			[]Lesson{with(chem, func(l *Lesson) { l.Flags = FlagEmpty })}, []Lesson{chem},
			[]want{{ChangeAdded, 1, nil}}},
		{"пара, ставшая отметкой неучебного дня, — отменена",
			[]Lesson{chem}, []Lesson{with(chem, func(l *Lesson) { l.Flags = FlagNonStudy })},
			[]want{{ChangeRemoved, 1, nil}}},
		{"дистанционно — правка формата", []Lesson{chem}, []Lesson{with(chem, func(l *Lesson) { l.Flags = FlagRemote })},
			[]want{{ChangeUpdated, 1, []string{"flags"}}}},
		{"порядок — по времени после правки",
			[]Lesson{chem, diffLesson(2, "2025-09-15", 625, "Физика")},
			[]Lesson{with(chem, func(l *Lesson) { l.MinuteFrom, l.MinuteTo = 720, 815 }), with(diffLesson(2, "2025-09-15", 625, "Физика"), func(l *Lesson) { l.Classroom = "5" })},
			[]want{{ChangeUpdated, 2, []string{"classroom"}}, {ChangeMoved, 1, []string{"minute_from", "minute_to"}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Diff(tt.before, tt.after)
			if len(got) != len(tt.want) {
				t.Fatalf("правок %d, ожидалось %d: %+v", len(got), len(tt.want), got)
			}
			for i, w := range tt.want {
				c := got[i]
				if c.Kind != w.kind || c.lesson().ID != w.id || !slices.Equal(c.Fields, w.fields) {
					t.Errorf("правка %d = %s id %d %v, ожидалось %s id %d %v", i, c.Kind, c.lesson().ID, c.Fields, w.kind, w.id, w.fields)
				}
				if (c.Before == nil) != (c.Kind == ChangeAdded) || (c.After == nil) != (c.Kind == ChangeRemoved) {
					t.Errorf("правка %d: стороны не соответствуют виду %s", i, c.Kind)
				}
			}
		})
	}
}

func with(l Lesson, edit func(*Lesson)) Lesson {
	l.Staff = slices.Clone(l.Staff)
	edit(&l)
	return l
}
