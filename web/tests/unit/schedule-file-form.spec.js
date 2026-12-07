import './setup';
import { expect } from 'chai';
import { mount } from '@vue/test-utils';
import ScheduleForm from '@/components/ScheduleForm.vue';
import mockAxios from './helpers/axiosMock';

async function flush() {
  await new Promise((resolve) => { setTimeout(resolve, 0); });
  await new Promise((resolve) => { setTimeout(resolve, 0); });
  await new Promise((resolve) => { setTimeout(resolve, 0); });
}

const templates = [{
  id: 11, name: 'Deploy', app: 'bash', survey_vars: [],
}];

function respondTo(url, item) {
  if (url.endsWith('/templates')) return templates;
  if (/\/schedules\/\d+$/.test(url)) return item;
  if (url.endsWith('/schedules/validate')) return {};
  return {};
}

function mountFileForm(props = {}) {
  return mount(ScheduleForm, {
    props: {
      projectId: 7,
      timezone: 'UTC',
      type: 'file',
      itemId: 'new',
      features: {},
      fileRoots: ['/srv/semaphore/watch'],
      ...props,
    },
    global: {
      mocks: { $t: (k) => k },
      stubs: { TaskParamsForm: true },
    },
  });
}

describe('ScheduleForm.vue file trigger', () => {
  let http;

  beforeEach(() => {
    http = mockAxios();
  });

  afterEach(() => {
    http.restore();
  });

  it('renders the watch path and the four event types with the configured roots', async () => {
    http.respond((c) => respondTo(c.url));
    const wrapper = mountFileForm();
    await flush();

    expect(wrapper.find('[data-testid="scheduleForm-fileTrigger"]').exists()).to.equal(true);
    expect(wrapper.find('[data-testid="scheduleForm-watchPath"]').exists()).to.equal(true);
    ['create', 'write', 'rename', 'remove'].forEach((kind) => {
      expect(wrapper.find(`[data-testid="scheduleForm-fileEvent-${kind}"]`).exists())
        .to.equal(true, `event checkbox ${kind}`);
    });
    expect(wrapper.find('[data-testid="scheduleForm-fileNoRoots"]').exists()).to.equal(false);
    expect(wrapper.find('[data-testid="scheduleForm-nextRun"]').exists()).to.equal(false, 'file triggers have no next-run table');
  });

  it('warns when no allowed roots are configured', async () => {
    http.respond((c) => respondTo(c.url));
    const wrapper = mountFileForm({ fileRoots: [] });
    await flush();

    expect(wrapper.find('[data-testid="scheduleForm-fileNoRoots"]').exists()).to.equal(true);
  });

  it('saves a file schedule with the path and selected events and no cron fields', async () => {
    http.respond((c) => {
      if (c.method === 'post' && c.url.endsWith('/schedules')) return { id: 9 };
      return respondTo(c.url);
    });
    const wrapper = mountFileForm();
    await flush();

    wrapper.vm.item.name = 'inbox watch';
    wrapper.vm.item.template_id = 11;
    wrapper.vm.item.watch_path = '/srv/semaphore/watch/inbox';
    wrapper.vm.fileEvents = ['create', 'write', 'rename'];
    await flush();

    await wrapper.vm.save();

    expect(wrapper.vm.formError).to.equal(null);
    const post = http.requests.find((r) => r.method === 'post' && r.url === '/api/project/7/schedules');
    expect(post, 'POST schedule').to.not.equal(undefined);
    expect(post.data.type).to.equal('file');
    expect(post.data.watch_path).to.equal('/srv/semaphore/watch/inbox');
    expect(post.data.file_events).to.deep.equal(['create', 'write', 'rename']);
    expect(post.data.cron_format).to.equal('');
    expect(post.data.run_at).to.equal(null);
    expect(post.data.delete_after_run).to.equal(false);
    expect(post.data.template_id).to.equal(11);
  });

  it('blocks save without a watch path or event selection', async () => {
    http.respond((c) => respondTo(c.url));
    const wrapper = mountFileForm();
    await flush();

    wrapper.vm.item.name = 'inbox watch';
    wrapper.vm.item.template_id = 11;
    wrapper.vm.item.watch_path = '';
    wrapper.vm.fileEvents = [];

    await wrapper.vm.beforeSave().catch(() => {});
    expect(wrapper.vm.formError).to.not.equal(null);
  });

  it('populates the event checkboxes from a loaded file schedule', async () => {
    http.respond((c) => respondTo(c.url, {
      id: 3,
      name: 'inbox',
      template_id: 11,
      type: 'file',
      watch_path: '/srv/semaphore/watch/feed',
      file_events: ['create', 'remove'],
      active: true,
    }));
    const wrapper = mountFileForm({ itemId: 3 });
    await flush();
    await flush();

    expect(wrapper.vm.item.watch_path).to.equal('/srv/semaphore/watch/feed');
    expect(wrapper.vm.fileEvents).to.deep.equal(['create', 'remove']);
  });
});
