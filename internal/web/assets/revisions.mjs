import { snapshot, diffLessons } from "./changes.mjs";

// Что поменялось в версии, решает ядро (schedule.Diff) — то же, что у бота.
// Здесь правки только нормализуются для показа. Ответ, сохранённый на
// устройстве до того, как ядро стало присылать changes, сравнивается
// по-старому; тема занятия правкой не считается и там.
export function revisionChanges(revision) {
  const normalize = rows => snapshot({ days: [{ items: rows || [] }] }).map(({ topic, ...l }) => l);
  if (!Array.isArray(revision?.changes))
    return diffLessons(normalize(revision?.before), normalize(revision?.after));
  const one = l => (l ? normalize([l])[0] || null : null);
  return revision.changes.map(c => ({ kind: c.kind, before: one(c.before), after: one(c.after), fields: c.fields || [] }));
}

// A git-style patch keeps unchanged lessons and both sides of an edit. Removed
// lessons keep their original day/time, including moves outside the current day.
export function revisionRows(revision, grid) {
  // Number by the bell slot, never by position among lessons in this snapshot.
  // Keep each side's metadata separately so a moved lesson has both numbers.
  const numbered = (rows) => {
    const source = new Map((rows || []).map((l) => [l.id, l]));
    return snapshot({ days: [{ items: rows || [] }] }).map((l) => {
      const original = source.get(l.id);
      const slot =
        (grid?.times || []).find(
          (t) => original.time_id > 0 && t.id === original.time_id,
        ) ||
        (grid?.times || []).find(
          (t) =>
            l.minute_to > l.minute_from &&
            t.minute_from === l.minute_from &&
            t.minute_to === l.minute_to,
        );
      const number = original.number > 0 ? original.number : slot?.number || 0;
      return { ...l, number };
    });
  };
  const before = numbered(revision.before),
    after = numbered(revision.after);
  // Тему вуз проставляет задним числом: она не часть версии расписания.
  for (const l of [...before, ...after]) delete l.topic;
  const changes = revisionChanges(revision),
    added = new Set(changes.filter((c) => c.after).map((c) => c.after.id)),
    removed = new Set(changes.filter((c) => c.before).map((c) => c.before.id));
  return [
    ...after.map((l) => ({
      ...l,
      revisionKind: added.has(l.id) ? "added" : "unchanged",
    })),
    ...before
      .filter((l) => removed.has(l.id))
      .map((l) => ({ ...l, revisionKind: "removed" })),
  ].sort(
    (a, b) =>
      a.date.localeCompare(b.date) ||
      a.minute_from - b.minute_from ||
      a.id - b.id ||
      (a.revisionKind === "removed" ? -1 : 1),
  );
}
