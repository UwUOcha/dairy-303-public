package importdata

import (
	"context"
	"errors"
)

var ErrAuth = errors.New("provider: authentication failed")

// ErrUnavailable отличает сбой связи с источником от ошибки конкретной группы.
var ErrUnavailable = errors.New("источник недоступен")

type Source interface {
	GroupTree(context.Context) (GroupTree, error)
	Month(context.Context, int64, int, int) (MonthSchedule, error)
	HasStaffDirectory(context.Context) (bool, error)
	StaffDirectory(context.Context) (StaffDirectory, error)
}

// TeacherMonth — расписание одной учётной записи преподавателя за месяц.
//
// Занятия — те же, что в лентах групп, с теми же id. Аудитория названа
// неполно: общая лекция приходит один раз с якорной группой в GroupID, у пары
// подгруппы GroupID бывает пуст. Ядро достраивает её по id пары из лент групп.
type TeacherMonth struct {
	// AccountID — внутренний id учётной записи (staff_accounts.account_id).
	AccountID   int64
	Year, Month int
	FetchedAt   string
	Lessons     []Lesson
	LessonTimes []LessonTime
}

// TeacherSource — необязательная возможность источника: расписание
// преподавателя целиком, отдельным запросом. Без неё расписание
// преподавателя собирается только из лент групп.
type TeacherSource interface {
	HasTeacherSchedule(context.Context) (bool, error)
	TeacherMonth(ctx context.Context, account int64, year, month int) (TeacherMonth, error)
}
