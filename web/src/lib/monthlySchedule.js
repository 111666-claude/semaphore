// Shared helpers for the monthly Nth/last-weekday schedule type
// (db.ScheduleTypeMonthlyWeekday = "monthly_weekday").
//
// Weekday numbering matches Go's time.Weekday and the backend:
// 0 = Sunday, 1 = Monday, ..., 6 = Saturday (also the JS Date.getDay()
// convention). month_week uses 1..5 for the Nth occurrence and -1 for the
// last occurrence of the weekday in the month; months without a fifth
// occurrence simply have no match and the backend skips them.

export const MONTHLY_WEEKDAY_TYPE = 'monthly_weekday';
export const MONTH_WEEK_LAST = -1;

export const WEEKDAY_OPTIONS = [
  { value: 0, title: 'Sunday' },
  { value: 1, title: 'Monday' },
  { value: 2, title: 'Tuesday' },
  { value: 3, title: 'Wednesday' },
  { value: 4, title: 'Thursday' },
  { value: 5, title: 'Friday' },
  { value: 6, title: 'Saturday' },
];

export const MONTH_WEEK_OPTIONS = [
  { value: 1, title: 'First' },
  { value: 2, title: 'Second' },
  { value: 3, title: 'Third' },
  { value: 4, title: 'Fourth' },
  { value: 5, title: 'Fifth' },
  { value: MONTH_WEEK_LAST, title: 'Last' },
];

const ORDINAL_WORDS = {
  1: 'First',
  2: 'Second',
  3: 'Third',
  4: 'Fourth',
  5: 'Fifth',
};

// Time zones offered before the browser's full Intl list. The list is
// filterable in the autocomplete; the backend validates the final value with
// time.LoadLocation, so an unknown zone is rejected on save/preview.
const PREFERRED_TIMEZONES = [
  'UTC',
  'Europe/London',
  'Europe/Paris',
  'Europe/Berlin',
  'America/New_York',
  'America/Chicago',
  'America/Los_Angeles',
  'Asia/Hong_Kong',
  'Asia/Shanghai',
  'Asia/Tokyo',
  'Australia/Sydney',
  'Pacific/Auckland',
];

export function weekdayName(weekday) {
  const option = WEEKDAY_OPTIONS.find((o) => o.value === Number(weekday));
  return option ? option.title : '';
}

export function monthWeekLabel(monthWeek) {
  const n = Number(monthWeek);
  if (n === MONTH_WEEK_LAST) {
    return 'Last';
  }
  return ORDINAL_WORDS[n] || '';
}

export function formatLocalTime(hour, minute) {
  const h = Number(hour) || 0;
  const m = Number(minute) || 0;
  return `${String(h).padStart(2, '0')}:${String(m).padStart(2, '0')}`;
}

// Parses an <input type="time"> value ("HH:MM") into { hour, minute }.
// Returns null for an empty or malformed value.
export function parseLocalTime(value) {
  if (typeof value !== 'string') {
    return null;
  }
  const match = /^(\d{2}):(\d{2})$/.exec(value.trim());
  if (!match) {
    return null;
  }
  const hour = Number(match[1]);
  const minute = Number(match[2]);
  if (hour > 23 || minute > 59) {
    return null;
  }
  return { hour, minute };
}

// Human-readable one-line description used by the schedule list row, e.g.
// "First Thursday at 09:00 (Europe/London)".
export function describeMonthlyWeekday(rule) {
  if (!rule) {
    return '';
  }
  const occurrence = monthWeekLabel(rule.month_week);
  const weekday = weekdayName(rule.weekday);
  const time = formatLocalTime(rule.local_hour, rule.local_minute);
  const parts = [];
  if (occurrence && weekday) {
    parts.push(`${occurrence} ${weekday}`);
  } else if (weekday) {
    parts.push(weekday);
  }
  if (time) {
    parts.push(`at ${time}`);
  }
  if (rule.timezone) {
    parts.push(`(${rule.timezone})`);
  }
  return parts.join(' ');
}

// Returns timezone autocomplete options: the preferred zones first (deduped),
// then every IANA zone the browser knows.
export function timezoneOptions() {
  let zones = [];
  try {
    if (typeof Intl !== 'undefined' && typeof Intl.supportedValuesOf === 'function') {
      zones = Intl.supportedValuesOf('timeZone');
    }
  } catch {
    zones = [];
  }
  const seen = new Set();
  const options = [];
  const push = (tz) => {
    if (tz && !seen.has(tz)) {
      seen.add(tz);
      options.push({ value: tz, title: tz });
    }
  };
  PREFERRED_TIMEZONES.forEach(push);
  zones.forEach(push);
  return options;
}
