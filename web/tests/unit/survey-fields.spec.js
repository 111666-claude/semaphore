import './setup';
import { expect } from 'chai';
import { toRaw } from 'vue';
import { mount } from '@vue/test-utils';
import SurveyFields from '@/components/SurveyFields.vue';
import WorkflowVarAssign from '@/components/workflow/WorkflowVarAssign.vue';

const vars = [
  {
    name: 'image_tag', title: 'Image tag', type: '', required: true,
  },
  { name: 'replicas', title: 'Replicas', type: 'int' },
  {
    name: 'env', title: 'Env', type: 'enum', values: [{ name: 'prod', value: 'prod' }],
  },
  {
    name: 'subnets', title: 'Subnets', type: 'select', values: [{ name: 'a', value: 'a' }, { name: 'b', value: 'b' }],
  },
  { name: 'notes', title: 'Notes', type: 'text' },
  { name: 'token', title: 'Token', type: 'secret' },
];

const workflowVars = [
  { name: 'tag', title: 'Release tag', type: '' },
  { name: 'count', title: 'count', type: 'int' },
];

function mountFields(props = {}) {
  return mount(SurveyFields, {
    props: {
      vars, value: { image_tag: 'static', subnets: ['a', 'b'] }, secretValue: {}, ...props,
    },
    global: {
      mocks: { $t: (k, params) => (params ? `${k}:${JSON.stringify(params)}` : k) },
      stubs: { WorkflowVarAssign: true },
    },
  });
}

// The label of a field. Vuetify 3 draws an outlined field's label twice: in the field and,
// floating, in the notch of the outline (aria-hidden) — the second one is left out.
const LABEL = '.v-field-label:not(.v-field-label--floating)';

function labels(w) {
  return w.findAll(LABEL).map((l) => l.text());
}

describe('SurveyFields.vue', () => {
  describe('fields by type', () => {
    it('renders one field per variable, required ones starred, secrets masked', () => {
      const w = mountFields();
      expect(labels(w)).to.deep.equal(['Image tag *', 'Replicas', 'Env', 'Subnets', 'Notes', 'Token']);
      expect(w.findAll('.v-select').length).to.equal(2);
      // Vuetify 3: an auto-grow v-textarea measures itself with a hidden sizer textarea
      expect(w.findAll('textarea:not(.v-textarea__sizer)').length).to.equal(1);
      expect(w.find('.masked-secret-input').exists()).to.equal(true);
    });

    it('edits the given objects in place', async () => {
      const value = { image_tag: 'static', subnets: [] };
      const secretValue = {};
      const w = mountFields({ value, secretValue });
      const inputs = w.findAll('input[type="text"], input:not([type])');
      await inputs[0].setValue('1.2.3');
      expect(value.image_tag).to.equal('1.2.3');
      await w.find('.masked-secret-input input').setValue('s3cr3t');
      expect(secretValue.token).to.equal('s3cr3t');
    });

    it('follows a replaced value object', async () => {
      const w = mountFields();
      const next = { image_tag: 'next', subnets: [] };
      await w.setProps({ value: next });
      // Vue 3 hands out the reactive proxy of the object; the object behind it is `next` itself
      expect(toRaw(w.vm.env)).to.equal(next);
      expect(w.find('input').element.value).to.equal('next');
    });

    it('removes a chip of a select variable from the shared object', () => {
      const value = { image_tag: 'x', subnets: ['a', 'b'] };
      const w = mountFields({ value });
      w.vm.removeSelectedItem('subnets', 0);
      expect(value.subnets).to.deep.equal(['b']);
      w.vm.removeSelectedItem('missing', 0);
      w.vm.removeSelectedItem('image_tag', 0);
      expect(value.image_tag).to.equal('x');
    });

    it('shows no assign buttons without workflow variables', () => {
      const w = mountFields();
      expect(w.findAllComponents(WorkflowVarAssign).length).to.equal(0);
      expect(w.find('.SurveyFields__bound').exists()).to.equal(false);
    });
  });

  describe('workflow variable bindings', () => {
    it('offers an assign button on every non-secret field, even with an empty list', () => {
      const empty = mountFields({ workflowVars: [] });
      expect(empty.findAllComponents(WorkflowVarAssign).length).to.equal(5);
      const w = mountFields({ workflowVars });
      expect(w.findAllComponents(WorkflowVarAssign).length).to.equal(5);
      w.findAllComponents(WorkflowVarAssign).forEach((a) => {
        expect(a.props('vars')).to.deep.equal(workflowVars);
      });
    });

    it('emits bind(var, workflow_var) when a workflow variable is picked for a field', () => {
      const w = mountFields({ workflowVars });
      // Assign buttons follow the survey order: image_tag, replicas, env, subnets, notes.
      w.findAllComponents(WorkflowVarAssign)[1].vm.$emit('select', 'count');
      expect(w.emitted('bind')).to.deep.equal([['replicas', 'count']]);
    });

    it('renders a bound field read-only with the workflow variable and an unbind cross', async () => {
      const w = mountFields({ workflowVars, surveyInputs: [{ var: 'image_tag', workflow_var: 'tag' }] });
      const bound = w.find('.SurveyFields__bound');
      expect(bound.exists()).to.equal(true);
      const input = bound.find('input');
      expect(input.attributes('readonly')).to.equal('');
      expect(input.element.value).to.equal('Release tag (tag)');
      expect(bound.find(LABEL).text()).to.equal('Image tag *');
      expect(bound.find('.mdi-link-variant').exists()).to.equal(true);
      expect(bound.text()).to.contain('workflowNodeSurveyInputsBoundHint');
      expect(w.findAllComponents(WorkflowVarAssign).length)
        .to.equal(4, 'the bound field has no assign button');

      await bound.find('.SurveyFields__unbind').trigger('click');
      expect(w.emitted('unbind')).to.deep.equal([['image_tag']]);
    });

    it('flags a binding whose workflow variable no longer exists', () => {
      const w = mountFields({ workflowVars, surveyInputs: [{ var: 'replicas', workflow_var: 'gone' }] });
      const bound = w.find('.SurveyFields__bound');
      expect(bound.find('input').element.value).to.equal('gone');
      expect(bound.text()).to.contain('workflowNodeSurveyInputsUnknown:{"name":"gone"}');
      // Vuetify 3: a field in error carries v-input--error (2: error--text)
      expect(bound.classes()).to.include('v-input--error');
    });

    it('never offers to bind a secret field', () => {
      const w = mountFields({ workflowVars });
      expect(w.vm.canBind({ name: 'token', type: 'secret' })).to.equal(false);
      expect(w.vm.canBind({ name: 'image_tag', type: '' })).to.equal(true);
    });
  });
});

describe('SurveyFields.vue bool flag', () => {
  const boolVars = [
    {
      name: 'dry_run', title: 'Dry run', type: 'bool', flag: '--dry-run', default_value: 'false',
    },
    {
      name: 'verbose', title: 'Verbose', type: 'bool', flag: '-v', default_value: 'true',
    },
  ];

  function mountBool(value = {}) {
    return mount(SurveyFields, {
      props: { vars: boolVars, value, secretValue: {} },
      global: {
        mocks: { $t: (k) => k },
        stubs: { WorkflowVarAssign: true },
      },
    });
  }

  it('renders a checkbox per bool variable', () => {
    const w = mountBool({});
    const checkboxes = w.findAllComponents({ name: 'VCheckbox' });
    expect(checkboxes).to.have.lengthOf(2);
    expect(w.find('[data-testid="surveyFields-var-dry_run"]').exists()).to.equal(true);
  });

  it('normalises string defaults to booleans in the shared value object', () => {
    const value = {};
    const w = mountBool(value);
    // default_value "false" / "true" are editor strings; the checkbox needs booleans.
    expect(value.dry_run).to.equal(false);
    expect(value.verbose).to.equal(true);
    expect(w.vm.env.dry_run).to.equal(false);
    expect(w.vm.env.verbose).to.equal(true);
  });

  it('treats the string "false" as unchecked, not as a truthy string', () => {
    const value = { dry_run: 'false', verbose: 'true' };
    mountBool(value);
    expect(value.dry_run).to.equal(false);
    expect(value.verbose).to.equal(true);
  });

  it('keeps JSON boolean answers as booleans', () => {
    const value = { dry_run: true, verbose: false };
    mountBool(value);
    expect(value.dry_run).to.equal(true);
    expect(value.verbose).to.equal(false);
  });

  it('toggling the checkbox writes a boolean into the environment', async () => {
    const value = { dry_run: false };
    const w = mountBool(value);
    const input = w.find('[data-testid="surveyFields-var-dry_run"] input[type="checkbox"]');
    expect(input.exists()).to.equal(true);
    await input.setValue(true);
    expect(value.dry_run).to.equal(true);
  });

  it('normalises a replaced value object', async () => {
    const w = mountBool({ dry_run: false });
    await w.setProps({ value: { dry_run: 'true' } });
    expect(w.vm.env.dry_run).to.equal(true);
  });
});

describe('WorkflowVarAssign.vue', () => {
  function mountAssign(list) {
    return mount(WorkflowVarAssign, {
      props: { vars: list },
      global: { mocks: { $t: (k) => k } },
    });
  }

  // Vuetify 3 teleports the (eager) menu content out of the component's element: the list is
  // looked up through its component.
  const list = (w) => w.findComponent({ name: 'VList' });

  it('lists the workflow variables with name and type and emits select', async () => {
    const w = mountAssign(workflowVars);
    const items = list(w).findAll('.WorkflowVarAssign__item');
    expect(items.length).to.equal(2);
    expect(items[0].text()).to.contain('Release tag');
    expect(items[0].text()).to.contain('tag · string');
    expect(items[1].text()).to.contain('count · int');
    await items[1].trigger('click');
    expect(w.emitted('select')).to.deep.equal([['count']]);
  });

  it('explains an empty list', () => {
    const w = mountAssign([]);
    expect(list(w).findAll('.WorkflowVarAssign__item').length).to.equal(0);
    expect(list(w).text()).to.contain('workflowNodeSurveyInputsNoWorkflowVars');
  });
});
