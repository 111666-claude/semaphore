import { expect } from 'chai';
import {
  WEEKDAY_OPTIONS,
  MONTH_WEEK_OPTIONS,
  monthWeekLabel,
  weekdayName,
  formatLocalTime,
  parseLocalTime,
  describeMonthlyWeekday,
  timezoneOptions,
  MONTH_WEEK_LAST,
} from '@/lib/monthlySchedule';

describe('lib/monthlySchedule', () => {
  it('uses Go/JS weekday numbering (0=Sunday..6=Saturday)', () => {
    expect(WEEKDAY_OPTIONS.map((o) => o.value)).to.deep.equal([0, 1, 2, 3, 4, 5, 6]);
    expect(weekdayName(4)).to.equal('Thursday');
    expect(weekdayName(0)).to.equal('Sunday');
    expect(weekdayName(99)).to.equal('');
  });

  it('offers ordinal 1..5 plus last (-1)', () => {
    expect(MONTH_WEEK_OPTIONS.map((o) => o.value)).to.deep.equal([1, 2, 3, 4, 5, MONTH_WEEK_LAST]);
    expect(monthWeekLabel(1)).to.equal('First');
    expect(monthWeekLabel(5)).to.equal('Fifth');
    expect(monthWeekLabel(-1)).to.equal('Last');
    expect(monthWeekLabel(0)).to.equal('');
  });

  it('formats and parses local HH:MM', () => {
    expect(formatLocalTime(9, 0)).to.equal('09:00');
    expect(formatLocalTime(23, 30)).to.equal('23:30');
    expect(parseLocalTime('09:00')).to.deep.equal({ hour: 9, minute: 0 });
    expect(parseLocalTime('00:00')).to.deep.equal({ hour: 0, minute: 0 });
    expect(parseLocalTime('24:00')).to.equal(null);
    expect(parseLocalTime('09:60')).to.equal(null);
    expect(parseLocalTime('')).to.equal(null);
    expect(parseLocalTime('nope')).to.equal(null);
  });

  it('describes the headline first-Thursday 09:00 Europe/London rule', () => {
    const text = describeMonthlyWeekday({
      timezone: 'Europe/London',
      weekday: 4,
      month_week: 1,
      local_hour: 9,
      local_minute: 0,
    });
    expect(text).to.equal('First Thursday at 09:00 (Europe/London)');
  });

  it('describes the last weekday and tolerates missing fields', () => {
    expect(describeMonthlyWeekday({
      timezone: 'UTC', weekday: 4, month_week: -1, local_hour: 18, local_minute: 30,
    })).to.equal('Last Thursday at 18:30 (UTC)');
    expect(describeMonthlyWeekday(null)).to.equal('');
    expect(describeMonthlyWeekday({ weekday: 0 })).to.equal('Sunday at 00:00');
  });

  it('builds timezone options with preferred zones first and deduped', () => {
    const options = timezoneOptions();
    expect(options.length).to.be.greaterThan(10);
    const values = options.map((o) => o.value);
    expect(new Set(values).size).to.equal(values.length, 'zones must be unique');
    expect(values).to.include('Europe/London');
    expect(values[0]).to.equal('UTC');
    expect(options[0].title).to.equal('UTC');
  });
});
