import { shift } from "./model.mjs";

// Личные заметки к занятиям.
//
// На сервере заметки хранятся только у участников списка допуска: там они
// живут в аккаунте и на устройстве не кэшируются. Всем остальным на открытом
// сайте — гостям и вошедшим не из списка — заметки держит браузер, и на сервер
// они не попадают. В демонстрации сервера нет, там они тоже в браузере.
export const NOTE_MAX = 2000;
export const DEMO_NOTES_KEY = "mp.notes.demo.v1";
export const LOCAL_NOTES_KEY = "mp.notes.local.v1";

const normal = (s) => String(s || "").trim().replace(/\s+/g, " ").toLocaleLowerCase("ru");
const key = (date, id) => `${date}:${id}`;

// attachNotes раскладывает заметки по занятиям.
//
// Сначала по идентификатору занятия. Если вуз пересоздал пару, идентификатор
// меняется, и тогда заметка узнаёт её в тот же день по времени начала и
// названию предмета. Неузнанные заметки возвращаются отдельно: пары в
// расписании больше нет, а написанное человеком терять нельзя.
export function attachNotes(lessons, notes) {
  const byLesson = new Map(), orphans = [], rest = [];
  const known = new Set(lessons.map((l) => key(l.date, l.id)));
  for (const n of notes) {
    const k = key(n.date, n.lesson_id);
    if (known.has(k) && !byLesson.has(k)) byLesson.set(k, n);
    else rest.push(n);
  }
  for (const n of rest) {
    const l = lessons.find((l) => l.date === n.date && !byLesson.has(key(l.date, l.id)) &&
      l.minute_from === n.minute_from && normal(l.discipline) === normal(n.discipline));
    if (l) byLesson.set(key(l.date, l.id), n);
    else orphans.push(n);
  }
  return { byLesson, orphans, of: (l) => byLesson.get(key(l.date, l.id)) };
}

// cleanNote повторяет серверную нормализацию, чтобы счётчик символов и
// сохранённый текст совпадали с тем, что человек видит.
export const cleanNote = (text) =>
  String(text || "").replace(/\r\n?/g, "\n").replace(/[\u0000-\u0008\u000b-\u001f\u007f]/g, "").trim();

// local — сайт открытый: если сервер заметки этому человеку не хранит, они
// переезжают в браузер, а не требуют входа.
export function createNotes({ demo = false, local = false, storage, fetcher = fetch, timeoutMs = 8000 } = {}) {
  // date → заметки этого дня; наличие ключа значит «день загружен».
  const days = new Map();
  // ready — заметки работают; local — хранятся в браузере; login — нужен
  // вход; error — сервер не ответил.
  let status = demo ? "ready" : "unknown";
  let inBrowser = demo;
  const browserKey = demo ? DEMO_NOTES_KEY : LOCAL_NOTES_KEY;

  const readBrowser = () => {
    try {
      const list = JSON.parse(storage?.getItem(browserKey) || "[]");
      return Array.isArray(list) ? list.filter((n) => n && typeof n.date === "string" && Number.isSafeInteger(n.lesson_id)) : [];
    } catch { return []; }
  };
  const writeBrowser = (list) => {
    try { storage?.setItem(browserKey, JSON.stringify(list)); } catch {}
  };
  // Отказ сервера на открытом сайте переводит заметки в браузер. Уже
  // загруженные дни забываем: они с сервера и перечитаются из браузера.
  const toBrowser = () => {
    inBrowser = true;
    status = "local";
    days.clear();
  };

  async function call(path, body) {
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), timeoutMs);
    try {
      const response = await fetcher("/notes/" + path, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
        cache: "no-store",
        signal: controller.signal,
      });
      const data = await response.json().catch(() => ({}));
      if (local && (response.status === 401 || data.code === "notes_local")) {
        toBrowser();
        return null;
      }
      if (response.status === 401) status = "login";
      if (!response.ok) {
        const e = new Error(data.error || "Заметки сейчас недоступны. Попробуйте ещё раз.");
        e.status = response.status;
        throw e;
      }
      status = "ready";
      return data;
    } catch (e) {
      if (!e.status) status = status === "ready" ? "ready" : "error";
      if (e.name === "AbortError") throw new Error("Сеть не отвечает. Попробуйте ещё раз.");
      throw e;
    } finally {
      clearTimeout(timer);
    }
  }

  const datesOf = (from, to) => {
    const dates = [];
    for (let d = from; d <= to && dates.length < 62; d = shift(d, 1)) dates.push(d);
    return dates;
  };
  const put = (n) => {
    const list = (days.get(n.date) || []).filter((x) => x.lesson_id !== n.lesson_id);
    days.set(n.date, n.text ? [...list, n] : list);
  };

  // load подтягивает заметки дней from..to. force — перечитать уже
  // загруженные: их могли поправить на другом устройстве.
  async function load(from, to, { force = false } = {}) {
    const dates = datesOf(from, to);
    if (!force && dates.every((d) => days.has(d))) return;
    if (status === "login") return;
    let list = inBrowser ? null : (await call("list", { from, to }))?.notes;
    if (inBrowser) list = readBrowser().filter((n) => n.date >= from && n.date <= to);
    for (const d of dates) days.set(d, []);
    for (const n of list || []) if (days.has(n.date)) days.get(n.date).push(n);
  }

  // save пишет заметку к занятию. Заметка, узнавшая пару по времени и
  // предмету, переезжает на новый идентификатор занятия: иначе после
  // следующей правки расписания её снова пришлось бы угадывать.
  async function save(lesson, text, previous = null) {
    text = cleanNote(text);
    const note = {
      date: lesson.date,
      lesson_id: lesson.id,
      minute_from: Math.max(0, Math.min(1439, lesson.minute_from || 0)),
      discipline: lesson.discipline || "",
      text,
      updated_at: Math.floor(Date.now() / 1000),
    };
    const moved = previous && previous.lesson_id !== lesson.id ? previous : null;
    if (!inBrowser) {
      const saved = await call("save", { date: note.date, lesson_id: note.lesson_id, minute_from: note.minute_from, discipline: note.discipline, text });
      if (saved?.note) Object.assign(note, saved.note);
      if (saved && moved) await call("delete", { date: moved.date, lesson_id: moved.lesson_id });
    }
    if (inBrowser) {
      const list = readBrowser().filter((n) => !(n.date === note.date && (n.lesson_id === note.lesson_id || n.lesson_id === moved?.lesson_id)));
      writeBrowser(text ? [...list, note] : list);
    }
    if (moved) put({ ...moved, text: "" });
    put(note);
    return text ? note : null;
  }

  async function remove(note) {
    if (!inBrowser) await call("delete", { date: note.date, lesson_id: note.lesson_id });
    if (inBrowser) writeBrowser(readBrowser().filter((n) => !(n.date === note.date && n.lesson_id === note.lesson_id)));
    put({ ...note, text: "" });
  }

  return {
    load,
    save,
    remove,
    has: (date) => days.has(date),
    between: (from, to) => datesOf(from, to).flatMap((d) => days.get(d) || []),
    get status() { return status; },
  };
}
