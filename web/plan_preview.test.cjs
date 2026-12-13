const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const dashboard = vm.createContext({ document: { addEventListener() {} } });
vm.runInContext(readFileSync(path.join(__dirname, 'static/app.js'), 'utf8'), dashboard);
const { renderPlanPreview } = dashboard;

function rowText(html, skill) {
    const row = [...html.matchAll(/<tbody>|<tr>([\s\S]*?)<\/tr>/g)]
        .find(match => match[1]?.includes(`>${skill}</th>`));
    assert.ok(row, `Missing skill row: ${skill}`);
    return [...row[1].matchAll(/<td>(.*?)<\/td>/g)]
        .map(cell => cell[1].replace(/<[^>]+>/g, ''));
}

test('renders actual and expected skill states using planner actions and ownership', () => {
    const html = renderPlanPreview({
        project: '/workspace',
        warnings: ['Unknown profile <stale>'],
        proposals: [
            { skill: '<wanted>', action: 'add', reason: 'in baseline but not installed' },
            { skill: 'obsolete', action: 'remove', owned: true, agent: 'claude', reason: 'not in baseline' },
            { skill: 'unowned', action: 'remove', owned: false, agent: 'claude', reason: 'unowned & retained' },
            { skill: 'manual', action: 'leave', agent: 'claude', reason: 'left in place' },
            { skill: 'wanted', action: 'leave', agent: 'claude', reason: 'in baseline' },
        ],
    });
    assert.match(html, /<th scope="col">Actual<\/th><th scope="col">Expected after apply<\/th>/);
    assert.deepEqual(rowText(html, '&lt;wanted&gt;'), ['Project-wide', 'Add', 'Missing', 'Installed', 'in baseline but not installed']);
    assert.deepEqual(rowText(html, 'obsolete'), ['claude', 'Remove', 'Installed', 'Absent', 'Owned link not in baseline']);
    assert.deepEqual(rowText(html, 'unowned'), ['claude', 'Keep', 'Installed', 'Installed', 'Manual cleanup candidate unowned &amp; retained']);
    assert.deepEqual(rowText(html, 'manual'), ['claude', 'Keep', 'Installed', 'Installed', 'left in place']);
    assert.deepEqual(rowText(html, 'wanted'), ['claude', 'Keep', 'Installed', 'Installed', 'in baseline']);
    assert.match(html, /Unknown profile &lt;stale&gt;/);
    assert.match(html, /Read-only preview/);
});

test('distinguishes an unset target from an empty comparison', () => {
    const bootstrap = renderPlanPreview({ project: '/workspace', bootstrap: true, proposals: [] });
    assert.match(bootstrap, /Set an explicit target to compare installed and expected skills/);
    assert.doesNotMatch(bootstrap, /<table>/);

    const empty = renderPlanPreview({ project: '/workspace', check: true, proposals: [] });
    assert.match(empty, /No installed or expected project skills to compare/);
    assert.doesNotMatch(empty, /<table>/);
});
