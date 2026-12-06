import './setup';
import { expect } from 'chai';
import { mount } from '@vue/test-utils';
import ScheduleForm from '@/components/ScheduleForm.vue';
import mockAxios from './helpers/axiosMock';

async function flush() {
  await new Promise((resolve) => { setTimeout(resolve, 0); });
  await new Promise((resolve) => { setTimeout(resolve, 0); });
}

const templates = [{
  id: 11, name: 'Deploy', app: 'bash', survey_vars: [],
}];

const previewResponse = {
  type: 'monthly_weekday',
  timezone: 'Europe/London',
  dst_policy: 'gap shift-forward; overlap first',
  next_run: '2027-01-07T09:00:00Z',
  next_runs: [
    '2027-01-07T09:00:00Z',
    '2027-02-04T09:00:00Z',
    '2027-03-04T09:00:00Z',
  ],
};

function respond(url, config) {
  if (url.endsWith('/templates')) return templates;
  if (url.endsWith('/schedules/preview')) return previewResponse;
  if (url.endsWith('/schedules/validate')) return {};
  if (config?.method === 'post' && url.endsWith('/schedules')) return { id: 9 };
  return {};
}

function mountMonthly(props = {}) {
  return mount(ScheduleForm, {
    props: {
      projectId: 7,
      timezone: 'Europe/London',
      type: 'monthly_weekday',
      itemId: 'new',
      features: {},
      ...props,
    },
    global: {
      mocks: { $t: (k) => k },
      stubs: { TaskParamsForm: true },
    },
  });
}

describe('ScheduleForm.vue monthly weekday mode', () => {
  let http;

  beforeEach(() => {
    http = mockAxios();
    http.respond((c) => respond(c.url, c));
  });

  afterEach(() => {
    http.restore();
  });

  it('renders the calendar controls with the first-Thursday 09:00 defaults', async () => {
    const wrapper = mountMonthly();
    await flush();
    await new Promise((r) => {
      setTimeout(r, 350);
    }); // debounced preview
    await flush();

    expect(wrapper.find('[data-testid="scheduleForm-monthly"]').exists()).to.equal(true);
    expect(wrapper.find('[data-testid="scheduleForm-monthWeek"]').exists()).to.equal(true);
    expect(wrapper.find('[data-testid="scheduleForm-weekday"]').exists()).to.equal(true);
    expect(wrapper.find('[data-testid="scheduleForm-monthlyTime"]').exists()).to.equal(true);
    expect(wrapper.find('[data-testid="scheduleForm-timezone"]').exists()).to.equal(true);

    expect(wrapper.vm.item.month_week).to.equal(1);
    expect(wrapper.vm.item.weekday).to.equal(4);
    expect(wrapper.vm.monthlyTime).to.equal('09:00');
    expect(wrapper.vm.item.timezone).to.equal('Europe/London');
    expect(wrapper.vm.item.local_hour).to.equal(9);
    expect(wrapper.vm.item.local_minute).to.equal(0);

    const previewCall = http.requests.find((r) => r.url.endsWith('/schedules/preview'));
    expect(previewCall, 'preview request').to.not.equal(undefined);
    expect(previewCall.data).to.include({
      type: 'monthly_weekday',
      timezone: 'Europe/London',
      weekday: 4,
      month_week: 1,
      local_hour: 9,
      local_minute: 0,
    });

    // The server preview drives the Next run table in the rule zone.
    const serverRow = wrapper.find('[data-testid="scheduleForm-nextRunServer"]');
    expect(serverRow.text()).to.contain('Europe/London');
    expect(serverRow.text()).to.contain('2027-01-07');
    expect(serverRow.text()).to.contain('09:00');

    wrapper.unmount();
  });

  it('loads an existing monthly schedule into the controls', async () => {
    http.respond((c) => {
      if (/\/schedules\/\d+$/.test(c.url)) {
        return {
          id: 3,
          name: 'last-thu',
          template_id: 11,
          type: 'monthly_weekday',
          timezone: 'Europe/London',
          weekday: 4,
          month_week: -1,
          local_hour: 18,
          local_minute: 30,
          active: true,
        };
      }
      return respond(c.url, c);
    });

    const wrapper = mountMonthly({ itemId: 3 });
    await flush();
    await new Promise((r) => {
      setTimeout(r, 350);
    });
    await flush();

    expect(wrapper.vm.item.month_week).to.equal(-1);
    expect(wrapper.vm.item.weekday).to.equal(4);
    expect(wrapper.vm.monthlyTime).to.equal('18:30');
    expect(wrapper.vm.item.timezone).to.equal('Europe/London');

    const previewCall = http.requests.find((r) => r.url.endsWith('/schedules/preview'));
    expect(previewCall.data.month_week).to.equal(-1);
    expect(previewCall.data.local_hour).to.equal(18);
    expect(previewCall.data.local_minute).to.equal(30);

    wrapper.unmount();
  });

  it('saves the monthly rule payload with no cron expression', async () => {
    const wrapper = mountMonthly();
    await flush();
    await new Promise((r) => {
      setTimeout(r, 350);
    });
    await flush();

    wrapper.vm.item.name = 'maintenance';
    wrapper.vm.item.template_id = 11;
    await flush(); // let the inputs pick up the values before v-form validates
    await wrapper.vm.save();

    expect(wrapper.vm.formError).to.equal(null);
    const post = http.requests.find(
      (r) => r.method === 'post' && r.url === '/api/project/7/schedules',
    );
    expect(post, 'POST schedule').to.not.equal(undefined);
    expect(post.data.type).to.equal('monthly_weekday');
    expect(post.data.timezone).to.equal('Europe/London');
    expect(post.data.weekday).to.equal(4);
    expect(post.data.month_week).to.equal(1);
    expect(post.data.local_hour).to.equal(9);
    expect(post.data.local_minute).to.equal(0);
    expect(post.data.cron_format).to.equal('');
    expect(post.data.run_at).to.equal(null);
    expect(post.data.template_id).to.equal(11);

    wrapper.unmount();
  });
});
