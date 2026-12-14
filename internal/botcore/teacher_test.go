package botcore

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/UwUOcha/dairy-303-public/internal/api"
	"github.com/UwUOcha/dairy-303-public/internal/importdata"
	"github.com/UwUOcha/dairy-303-public/internal/store"
)

// teacherBot поднимает настоящие store и raspd: расписание преподавателя
// складывается из пар групп в базе, и заглушка проверяла бы саму себя.
//
// Сегодня у Лободы поток в ГР-12 и ГР-22, у Смирнова и Смирновой — по паре в
// ГР-12. Возвращает бота, базу, сегодняшнюю дату и id преподавателей по
// фамилиям.
func teacherBot(t *testing.T) (*Bot, *store.DB, string, map[string]int64) {
	t.Helper()
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.SaveGroupTree(ctx, importdata.GroupTree{
		Departments: []importdata.Department{{ID: 10, Name: "Учебный факультет"}},
		Groups: []importdata.Group{
			{ID: 232, Name: "ГР-12", DepartmentID: 10, Course: 1, Active: true},
			{ID: 39, Name: "ГР-22", DepartmentID: 10, Course: 2, Active: true},
		},
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	date := now.Format("2006-01-02")
	times := []importdata.LessonTime{
		{ID: 1, MinuteFrom: 8*60 + 30, MinuteTo: 10*60 + 5, Label: "08:30 - 10:05"},
		{ID: 2, MinuteFrom: 10*60 + 25, MinuteTo: 12 * 60, Label: "10:25 - 12:00"},
	}
	flow := importdata.Lesson{ID: 1, Date: date, LessonTimeID: 1, Discipline: "Анатомия", ClassType: "Лек",
		Classroom: "305", Audience: importdata.AudienceFlow, Staff: []importdata.Staff{{ID: 501, Name: "Лобода Н.Б."}}}
	for _, ms := range []importdata.MonthSchedule{
		{GroupID: 232, Lessons: []importdata.Lesson{flow,
			{ID: 2, Date: date, LessonTimeID: 2, Discipline: "Физика", Staff: []importdata.Staff{{ID: 502, Name: "Смирнов В.В."}}},
			{ID: 3, Date: date, LessonTimeID: 2, Discipline: "Химия", Staff: []importdata.Staff{{ID: 503, Name: "Смирнова Г.О."}}},
		}},
		{GroupID: 39, Lessons: []importdata.Lesson{flow}},
	} {
		ms.Year, ms.Month, ms.LessonTimes = now.Year(), int(now.Month()), times
		if _, err := db.SaveMonth(ctx, ms); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SaveSubgroups(ctx, 39, []importdata.Subgroup{{ID: 61, Name: "ГР-22/1"}, {ID: 62, Name: "ГР-22/2"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveStaffDirectory(ctx, importdata.StaffDirectory{Staff: []importdata.StaffDetails{
		{ID: 501, Name: "Лобода Н.Б.", FullName: "Лобода Надежда Борисовна"},
		{ID: 502, Name: "Смирнов В.В.", FullName: "Смирнов Владимир Владимирович"},
		{ID: 503, Name: "Смирнова Г.О.", FullName: "Смирнова Галина Олеговна"},
	}}, now); err != nil {
		t.Fatal(err)
	}

	sock := filepath.Join(t.TempDir(), "api.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: api.NewServer(db, featureSync{}, time.UTC, 24*time.Hour, log).Handler()}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	client := api.NewClient(sock)

	ids := map[string]int64{}
	for _, name := range []string{"Лобода", "Смирнов", "Смирнова"} {
		found, err := client.FindTeachers(ctx, name, 1)
		if err != nil || len(found) != 1 {
			t.Fatalf("преподаватель %s: %+v %v", name, found, err)
		}
		ids[name] = found[0].ID
	}
	return New(client, 180, log), db, date, ids
}

func idArg(id int64) string { return strconv.FormatInt(id, 10) }

// Человек, который пришёл в бот и написал фамилию, — преподаватель: ему выбор
// и есть настройка, как студенту выбор группы. Но фамилия студента может
// совпасть с преподавательской, поэтому под первым расписанием есть выход.
func TestNewUserTypingSurnameBecomesTeacher(t *testing.T) {
	b, db, _, ids := teacherBot(t)
	ctx := context.Background()
	u := Update{Platform: "tg", UserID: "1"}
	say := func(text string) []Reply {
		return handle(t, b, Update{Platform: u.Platform, UserID: u.UserID, Text: text})
	}
	press := func(data string) []Reply {
		return handle(t, b, Update{Platform: u.Platform, UserID: u.UserID, Callback: data})
	}

	if got := firstText(say("/start")); !strings.Contains(got, "Напишите свою фамилию") {
		t.Fatalf("приветствие не зовёт преподавателя: %q", got)
	}
	rs := say("лобода")
	got := firstText(rs)
	for _, want := range []string{"Готово", "Лобода Надежда Борисовна", "Анатомия", "ГР-12, ГР-22", "справочный характер"} {
		if !strings.Contains(got, want) {
			t.Errorf("в первом расписании нет %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Лобода Н.Б.") {
		t.Errorf("преподавателю показана его же фамилия вместо групп:\n%s", got)
	}
	if strings.Contains(got, "Чужая") || strings.Contains(got, "привязка не изменилась") {
		t.Errorf("новичка отправили в гости:\n%s", got)
	}
	loboda := ids["Лобода"]
	if !hasButton(rs, cb(cbTeacherUndo, idArg(loboda))) {
		t.Errorf("нет кнопки «это не я»: %+v", rs[0].Keyboard)
	}
	if rs[0].Menu == nil {
		t.Error("настроенному человеку не выдано нижнее меню")
	}
	user, err := db.User(ctx, "tg", "1")
	if err != nil || user.TeacherID != loboda || user.GroupID != 0 {
		t.Fatalf("привязка: %+v %v", user, err)
	}

	if got := firstText(say(MenuToday)); !strings.Contains(got, "Лобода Надежда Борисовна") || strings.Contains(got, "привязка не изменилась") {
		t.Errorf("«Сегодня» показывает не своё расписание преподавателя:\n%s", got)
	}
	if got := firstText(say("/week")); !strings.Contains(got, "Анатомия") || !strings.Contains(got, "ГР-12") {
		t.Errorf("неделя преподавателя:\n%s", got)
	}

	settings := say(MenuSettings)
	if !strings.Contains(settings[0].Keyboard.Rows[0][0].Label, "Преподаватель: Лобода Н.Б.") {
		t.Errorf("в настройках не видно преподавателя: %+v", settings[0].Keyboard)
	}
	if hasButton(settings, cbSubEdit) || hasButton(settings, cbTwinMen) {
		t.Errorf("у преподавателя в настройках подгруппа или копия: %+v", settings[0].Keyboard)
	}
	if notify := press(cbNotifyMen); !hasButton(notify, cbNotifyChg) ||
		!strings.Contains(firstText(notify), "расписание преподавателя") || strings.Contains(firstText(notify), "твоей группы") {
		t.Errorf("вкладка уведомлений преподавателя: %+v", notify[0])
	}
	// Кнопка подгруппы, оставшаяся с тех времён, когда человек был студентом,
	// не должна спрашивать подгруппы у несуществующей группы.
	if got := firstText(press(cbSubEdit)); strings.Contains(got, "недоступен") {
		t.Errorf("старая кнопка подгруппы: %q", got)
	}

	got = firstText(press(cb(cbTeacherUndo, idArg(loboda))))
	if !strings.Contains(got, "Выбор снят") || !strings.Contains(got, "Напиши название") {
		t.Errorf("после «это не я» нет приглашения выбрать заново: %q", got)
	}
	if user, _ := db.User(ctx, "tg", "1"); user.Configured() {
		t.Errorf("привязка не снята: %+v", user)
	}
}

// Студент, написавший фамилию преподавателя, хочет посмотреть его расписание,
// а не перестать быть студентом. Привязка меняется только кнопкой.
func TestStudentViewsTeacherAndAdoptsOnlyByButton(t *testing.T) {
	b, db, date, ids := teacherBot(t)
	ctx := context.Background()
	if err := db.SaveUser(ctx, store.User{Platform: "tg", ExtID: "2", GroupID: 39, SubgroupID: 61}.WithDefaults(180)); err != nil {
		t.Fatal(err)
	}
	say := func(text string) []Reply { return handle(t, b, Update{Platform: "tg", UserID: "2", Text: text}) }
	press := func(data string) []Reply { return handle(t, b, Update{Platform: "tg", UserID: "2", Callback: data}) }
	loboda := ids["Лобода"]

	rs := say("Лобода Надежда")
	if got := firstText(rs); !strings.Contains(got, "Расписание преподавателя — твоя привязка не изменилась") ||
		!strings.Contains(got, "Лобода Надежда Борисовна") {
		t.Fatalf("расписание преподавателя в гостях:\n%s", got)
	}
	if !hasButton(rs, cb(cbTeacherAdopt, idArg(loboda))) || hasButton(rs, cb(cbTeacherUndo, idArg(loboda))) {
		t.Errorf("кнопки гостя: %+v", rs[0].Keyboard)
	}
	// Стрелки листают преподавателя, а не возвращают к своей группе.
	if !hasButton(rs, cb(cbWeek, date, "t"+idArg(loboda))) {
		t.Errorf("неделя не помнит преподавателя: %+v", rs[0].Keyboard)
	}
	if got := firstText(press(cb(cbDay, date, "t"+idArg(loboda)))); !strings.Contains(got, "Лобода") {
		t.Errorf("листание вернуло в свою группу:\n%s", got)
	}
	if user, _ := db.User(ctx, "tg", "2"); user.GroupID != 39 || user.SubgroupID != 61 || user.TeacherID != 0 {
		t.Fatalf("просмотр изменил привязку: %+v", user)
	}

	got := firstText(press(cb(cbTeacherAdopt, idArg(loboda))))
	if !strings.Contains(got, "Теперь здесь расписание преподавателя") || !strings.Contains(got, "Группа <b>ГР-22</b> отвязана") ||
		!strings.Contains(got, "справочный характер") {
		t.Errorf("подтверждение привязки:\n%s", got)
	}
	if user, _ := db.User(ctx, "tg", "2"); user.TeacherID != loboda || user.GroupID != 0 || user.SubgroupID != 0 {
		t.Fatalf("«это я» не сделало преподавателя своим: %+v", user)
	}

	// Обратно — тем же путём, что и смена группы.
	rs = say("ГР-12")
	if got := firstText(rs); !strings.Contains(got, "Чужая группа") || !hasButton(rs, cb(cbAdopt, "232")) {
		t.Fatalf("группа у преподавателя открывается не в гостях:\n%s", got)
	}
	press(cb(cbAdopt, "232"))
	if user, _ := db.User(ctx, "tg", "2"); user.GroupID != 232 || user.TeacherID != 0 {
		t.Fatalf("группа не вытеснила преподавателя: %+v", user)
	}
}

// Однофамильцев бот не угадывает, а перечисляет. Кнопка из списка для
// новичка — та же настройка.
func TestNamesakesAreListed(t *testing.T) {
	b, db, _, ids := teacherBot(t)
	rs := handle(t, b, Update{Platform: "tg", UserID: "3", Text: "Смирнов"})
	if got := firstText(rs); !strings.Contains(got, "несколько преподавателей") {
		t.Fatalf("список однофамильцев:\n%s", got)
	}
	if !hasButton(rs, cb(cbTeacherPick, idArg(ids["Смирнов"]))) || !hasButton(rs, cb(cbTeacherPick, idArg(ids["Смирнова"]))) {
		t.Fatalf("в списке не оба: %+v", rs[0].Keyboard)
	}
	if label := rs[0].Keyboard.Rows[0][0].Label; label != "👤 Смирнов Владимир Владимирович" {
		t.Errorf("первым должен идти точный однофамилец, а подпись — полным именем: %q", label)
	}
	if hasButton(rs, cbBrowse) {
		t.Error("под списком одних преподавателей предложен обзор групп")
	}
	got := firstText(handle(t, b, Update{Platform: "tg", UserID: "3", Callback: cb(cbTeacherPick, idArg(ids["Смирнова"]))}))
	if !strings.Contains(got, "Смирнова Галина Олеговна") || !strings.Contains(got, "Химия") {
		t.Errorf("выбор из списка:\n%s", got)
	}
	if user, _ := db.User(context.Background(), "tg", "3"); user.TeacherID != ids["Смирнова"] {
		t.Errorf("выбор из списка не привязал новичка: %+v", user)
	}
}

// Утренняя рассылка преподавателю — его день, а не пустая группа.
func TestTeacherMorningDigest(t *testing.T) {
	b, _, _, ids := teacherBot(t)
	d, err := b.Digest(context.Background(), store.User{Platform: "tg", ExtID: "4", TeacherID: ids["Лобода"]}, store.NotifyMorning)
	if err != nil {
		t.Fatal(err)
	}
	if d.Empty || !strings.Contains(d.Text, "Доброе утро") || !strings.Contains(d.Text, "Лобода Надежда Борисовна") || !strings.Contains(d.Text, "Анатомия") {
		t.Fatalf("утро преподавателя: %+v", d)
	}
}

// Кнопка преподавателя живёт в переписке дольше его карточки. Пропавшее
// расписание — не сбой сервиса, и говорить надо именно это.
func TestGoneTeacherIsNotAnOutage(t *testing.T) {
	b, db, date, _ := teacherBot(t)
	if err := db.SaveUser(context.Background(), store.User{Platform: "tg", ExtID: "5", GroupID: 39}.WithDefaults(180)); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{cb(cbDay, date, "t999999"), cb(cbNextLesson, "t999999"), cb(cbTeacherPick, "999999"), cb(cbTeacherAdopt, "999999")} {
		got := firstText(handle(t, b, Update{Platform: "tg", UserID: "5", Callback: data}))
		if !strings.Contains(got, "больше нет в расписании") {
			t.Errorf("%s: %q", data, got)
		}
	}
	if user, _ := db.User(context.Background(), "tg", "5"); user.GroupID != 39 || user.TeacherID != 0 {
		t.Errorf("кнопка пропавшего преподавателя изменила привязку: %+v", user)
	}
}

// sentMessage — что рассыльщик отправил, вместе с кнопками.
type sentMessage struct {
	to, text string
	kb       *Keyboard
}

type kbSender struct{ msgs []sentMessage }

func (s *kbSender) Send(_ context.Context, to, text string, kb *Keyboard) error {
	s.msgs = append(s.msgs, sentMessage{to, text, kb})
	return nil
}
func (s *kbSender) Platform() string                      { return "tg" }
func (s *kbSender) Retryable(error) (time.Duration, bool) { return 0, false }
func (s *kbSender) Undeliverable(error) bool              { return false }

// Правка расписания преподавателя доходит до него сводкой «было → стало» с
// группами пары и оговоркой, что бот — копия, а не расписание вуза.
func TestTeacherChangeNewsReachesTeacher(t *testing.T) {
	b, db, _, ids := teacherBot(t)
	ctx := context.Background()
	if err := db.SaveUser(ctx, store.User{Platform: "tg", ExtID: "6", TeacherID: ids["Лобода"]}.WithDefaults(180)); err != nil {
		t.Fatal(err)
	}
	sender := &kbSender{}
	n := NewNotifier(b, b.api, sender, 1000, slog.New(slog.NewTextHandler(io.Discard, nil)))

	// Следующий месяц: его даты заведомо в будущем при любом часовом поясе.
	now := time.Now().UTC()
	next := time.Date(now.Year(), now.Month()+1, 10, 0, 0, 0, 0, time.UTC)
	date := next.Format("2006-01-02")
	month := func(classroom string) importdata.MonthSchedule {
		return importdata.MonthSchedule{GroupID: 232, Year: next.Year(), Month: int(next.Month()),
			LessonTimes: []importdata.LessonTime{{ID: 1, MinuteFrom: 8*60 + 30, MinuteTo: 10*60 + 5, Label: "08:30 - 10:05"}},
			Lessons: []importdata.Lesson{{ID: 70, Date: date, LessonTimeID: 1, Discipline: "Анатомия", Classroom: classroom,
				Staff: []importdata.Staff{{ID: 501, Name: "Лобода Н.Б."}}}}}
	}
	drain := func() {
		t.Helper()
		if err := n.drain(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.SaveMonth(ctx, month("305")); err != nil {
		t.Fatal(err)
	}
	drain()
	if len(sender.msgs) != 0 {
		t.Fatalf("первая загрузка месяца пришла новостью: %+v", sender.msgs)
	}
	if _, err := db.SaveMonth(ctx, month("412")); err != nil {
		t.Fatal(err)
	}
	drain()
	if len(sender.msgs) != 0 {
		t.Fatalf("новость до повторной проверки: %+v", sender.msgs)
	}
	if _, err := db.SaveMonth(ctx, month("412")); err != nil {
		t.Fatal(err)
	}
	drain()
	if len(sender.msgs) != 1 || sender.msgs[0].to != "6" {
		t.Fatalf("новость о правке: %+v", sender.msgs)
	}
	got := sender.msgs[0]
	for _, want := range []string{"Изменения в расписании", "Лобода Надежда Борисовна", "Анатомия в 08:30 (ГР-12)", "аудитория: 305 → 412", "сверьтесь с официальным"} {
		if !strings.Contains(got.text, want) {
			t.Errorf("в новости нет %q:\n%s", want, got.text)
		}
	}
	if strings.Contains(got.text, "твоём") {
		t.Errorf("преподавателю тыкают:\n%s", got.text)
	}
	if !hasButton([]Reply{{Keyboard: got.kb}}, cb(cbDay, date)) || !hasButton([]Reply{{Keyboard: got.kb}}, cb(cbChangesSet, changesOff)) {
		t.Errorf("кнопки новости: %+v", got.kb)
	}

	// Отписка — той же кнопкой, что и у студентов.
	handle(t, b, Update{Platform: "tg", UserID: "6", Callback: cb(cbChangesSet, changesOff)})
	if _, err := db.SaveMonth(ctx, month("500")); err != nil {
		t.Fatal(err)
	}
	drain()
	if len(sender.msgs) != 1 {
		t.Fatalf("новость после отписки: %+v", sender.msgs[1:])
	}
}

// Объявление уходит ровно согласованным текстом и без кнопок — в том числе
// тому, кто выключил уведомления.
func TestAnnouncementIsDeliveredVerbatim(t *testing.T) {
	b, db, _, _ := teacherBot(t)
	ctx := context.Background()
	if err := db.SaveUser(ctx, store.User{Platform: "tg", ExtID: "7", GroupID: 39, Notify: false}); err != nil {
		t.Fatal(err)
	}
	text := "🆕 <b>Обновление бота</b>\n\n<i>Подпись ✶</i>"
	if n, err := db.EnqueueAnnouncement(ctx, "test", text); err != nil || n != 1 {
		t.Fatalf("очередь: %d %v", n, err)
	}
	sender := &kbSender{}
	n := NewNotifier(b, b.api, sender, 1000, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := n.drain(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sender.msgs) != 1 || sender.msgs[0].to != "7" || sender.msgs[0].text != text || sender.msgs[0].kb != nil {
		t.Fatalf("доставлено: %+v", sender.msgs)
	}
}
