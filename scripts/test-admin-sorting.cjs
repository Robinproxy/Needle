const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const root = path.join(__dirname, '../internal/server/static');
const html = fs.readFileSync(path.join(root, 'admin.html'), 'utf8');
const source = fs.readFileSync(path.join(root, 'admin.js'), 'utf8');
assert.match(html, /<button[^>]*type="button"[^>]*id="refresh-admin"/);
assert(!html.includes('reload-nodes'));
assert(!source.includes('reload-nodes'));
assert.match(html, /name="provider_url" type="url"/);
assert(source.includes('target="_blank" rel="noopener noreferrer"'));

function element() {
  const children = new Map();
  return {textContent:'',hidden:false,value:'',dataset:{},attributes:{},events:{},
    classList:{toggle(){}},setCustomValidity(){},reset(){},focus(){this.focused=true;},showModal(){this.open=true;},close(){this.open=false;},
    setAttribute(key,value){this.attributes[key]=value;},
    addEventListener(key,listener){this.events[key]=listener;},
    querySelector(key){if(!children.has(key))children.set(key,element());return children.get(key);},
    append(row){(this.rows??=[]).push(row);},replaceChildren(fragment){this.rows=fragment?.rows??[];}};
}
const elements = new Map();
const get = id => {if(!elements.has(id))elements.set(id,element());return elements.get(id);};
get('profile-form').elements = {namedItem:name=>get('field-'+name)};
const buttons = ['billing','renewal','traffic'].map(key=>Object.assign(element(),{dataset:{sort:key}}));
const requests = [];
const ctx = {console,URL,AbortController,setTimeout,clearTimeout,location:{href:'https://needle.test/admin?check=1',reload(){ctx.reloads++;}},reloads:0,
  localStorage:{getItem:()=>null},window:{addEventListener(){}},
  document:{getElementById:get,documentElement:element(),querySelectorAll:()=>buttons,
    createElement:element,createDocumentFragment:element},
  fetch:async(url,options)=>{requests.push({url,options});return {ok:true,json:async()=>({nodes:ctx.fixtures,server_date:'2026-12-26',day_remaining_ms:ctx.remaining})};}};
vm.createContext(ctx);
vm.runInContext(source.replace(/\ncheckSession\(\);\s*$/, ''),ctx);
const base = {billing_currency:'USD',billing_period:'1m',billing_amount:'12',next_renewal:'2026-11-10',monthly_traffic_limit_gb:'500'};
const fixture = (id,values={})=>({...base,id,position:id,hostname:'node-'+id,...values});
const nodes = [
  fixture(1,{billing_period:'forever',billing_amount:'10',next_renewal:'2000-01-01',monthly_traffic_limit_gb:'0'}),
  fixture(2),
  fixture(3,{billing_period:'12m',billing_amount:'60',next_renewal:'2026-12-01',monthly_traffic_limit_gb:'1000'}),
  fixture(4,{billing_currency:'CNY',billing_amount:'0',next_renewal:'2026-11-03',monthly_traffic_limit_gb:'2000',provider_url:'https://example.com/billing?a=1&b=2'}),
  fixture(5,{billing_amount:'',billing_period:'',next_renewal:'',monthly_traffic_limit_gb:'0'}),
  fixture(6,{billing_amount:'5',next_renewal:'2026-11-03',monthly_traffic_limit_gb:'1000'}),
  fixture(7,{billing_currency:'CNY',billing_amount:'38',next_renewal:'2026-11-08'}),
  fixture(8,{billing_amount:'',next_renewal:'',monthly_traffic_limit_gb:''}),
];
const order = ()=>Array.from(ctx.sortedAdminNodes(),node=>node.id);
const click = key=>buttons.find(button=>button.dataset.sort===key).events.click();

(async()=>{
  get('refresh-admin').events.click();
  assert.equal(ctx.reloads,1);
  assert.equal(ctx.location.href,'https://needle.test/admin?check=1','brand must reload the current page without navigation');
  ctx.fixtures=structuredClone(nodes).reverse();
  await ctx.loadNodes();
  const original=JSON.stringify(ctx.fixtures);
  assert.deepEqual(order(),[1,2,3,4,5,6,7,8]);
  for (const [key,ascending,descending] of [
    ['billing',[4,7,3,6,2,1,5,8],[7,4,2,3,6,1,5,8]],
    ['renewal',[4,6,7,2,3,1,5,8],[3,2,7,4,6,1,5,8]],
    ['traffic',[2,7,3,6,4,1,5,8],[1,5,4,3,6,2,7,8]],
  ]) {
    click(key); assert.deepEqual(order(),ascending,key+' ascending');
    const active=buttons.find(button=>button.dataset.sort===key);
    assert.equal(active.attributes['aria-pressed'],'true');
    assert.equal(active.querySelector('.sort-indicator').textContent,'↑');
    assert(buttons.filter(button=>button!==active).every(button=>button.attributes['aria-pressed']==='false'));
    click(key); assert.deepEqual(order(),descending,key+' descending');
    assert.equal(active.querySelector('.sort-indicator').textContent,'↓');
    click(key); assert.deepEqual(order(),[1,2,3,4,5,6,7,8],key+' restored positions');
    assert.equal(active.attributes['aria-pressed'],'false');
  }
  assert.equal(JSON.stringify(ctx.fixtures),original,'sorting must not mutate saved positions or profile versions');
  assert(requests.every(request=>!request.options.method),'view sorting must not send profile mutations');
  click('traffic');click('renewal');
  assert.deepEqual(order(),[4,6,7,2,3,1,5,8],'switching column starts ascending');
  await ctx.loadNodes();
  assert.deepEqual(order(),[4,6,7,2,3,1,5,8],'reload after a save must retain the active sort');
  get('node-list').rows[0].querySelector('.node-edit').events.click();
  assert.equal(get('editor-title').textContent,'node-4','editing a sorted row must select its original node');
  assert.equal(get('field-position').value,4,'sorting must not rewrite the position in the editor');
  assert.equal(get('field-provider_url').value,nodes[3].provider_url,'the editor must load the saved provider URL');
  const linked=get('node-list').rows[0].querySelector('.provider-link');
  assert.equal(linked.href,nodes[3].provider_url);
  assert.equal(linked.hidden,false);
  assert.equal(get('node-list').rows[1].querySelector('.provider-link').hidden,true,'missing URL must not show a placeholder button');
  assert(!get('node-list').rows[0].innerHTML.includes(nodes[3].provider_url),'URLs must be assigned through DOM properties, not interpolated into HTML');
  for (const bad of ['javascript:alert(1)','data:text/html,<script>alert(1)</script>','file:///etc/passwd','ftp://example.com','//example.com','/admin','https://user:password@example.com']) {
    assert.equal(ctx.providerWebsite(bad),'','unsafe navigation must be rejected: '+bad);
  }
  assert.equal(ctx.providerWebsite('https://example.com'),'https://example.com/');
  assert.equal(ctx.providerWebsite('http://example.com:8080/billing'),'http://example.com:8080/billing');
  const edited={...nodes[3],provider_url:''};
  ctx.fixtures=nodes.map(node=>node.id===edited.id?edited:node);
  await ctx.loadNodes();
  assert.equal(get('node-list').rows[0].querySelector('.provider-link').hidden,true,'clearing the URL must hide the link on reload');

  // Adjacent supported prices can lose their fractional digits as JS Numbers.
  ctx.fixtures=[fixture(9,{billing_amount:'999999999999.000002'}),fixture(10,{billing_amount:'999999999999.000001'})];
  await ctx.loadNodes();click('billing');
  assert.deepEqual(order(),[10,9],'billing comparisons must preserve six decimal places');
  assert.equal(ctx.billingSortValue(fixture(11,{billing_period:'forever',billing_amount:'0'})).lifetime,false,'free lifetime plans have zero monthly cost');
  ctx.fixtures=[fixture(9,{monthly_traffic_limit_gb:'8999999.999999999'}),fixture(10,{monthly_traffic_limit_gb:'8999999.999999998'})];
  await ctx.loadNodes();click('traffic');
  assert.deepEqual(order(),[10,9],'large allowances one byte apart must keep their order');
  ctx.fixtures=[];await ctx.loadNodes();
  assert.equal(get('no-nodes').hidden,false);
  // Monthly traffic follows the original day even on multi-year plans.
  const options=html.match(/<select name="traffic_reset_mode"[^>]*>([\s\S]*?)<\/select>/)[1];
  assert.deepEqual(Array.from(options.matchAll(/value="([^"]+)"/g), m=>m[1]), ['on_renewal','custom']);
  assert.equal(ctx.nextResetDate('2027-02-27',31),'2027-02-28');
  assert.equal(ctx.nextResetDate('2028-02-28',31),'2028-02-29');
  assert.equal(ctx.nextResetDate('2028-02-29',31),'2028-03-31');
  assert.equal(ctx.nextResetDate('2026-12-26',26),'2027-01-26');
  const schedule=fixture(2,{expires_at:'2026-12-27',billing_period:'36m',next_traffic_reset:'2026-12-27'});
  ctx.openEditor(schedule);
  const mode=get('field-traffic_reset_mode'), day=get('field-traffic_reset_day');
  const preview=()=>get('traffic-reset').textContent;
  assert(day.disabled && get('custom-reset').hidden);
  assert.match(preview(),/2026-12-27/);
  assert.equal(mode.value,'on_renewal');
  get('field-expires_at').value='2026-12-26';get('field-expires_at').events.input();
  assert.match(preview(),/2027-01-26/);
  get('field-expires_at').value='2027-01-28';get('field-expires_at').events.input();
  assert.match(preview(),/2026-12-28/);
  mode.value='custom';mode.events.change();
  assert(!day.disabled && !get('custom-reset').hidden);
  day.value='0';day.events.input();assert.equal(preview(),'');
  day.value='15';day.events.input();assert.match(preview(),/2027-01-15/);
  vm.runInContext("adminCSRF = 'test-csrf';",ctx);
  const form=get('profile-form');
  form.reportValidity=()=>true;
  const submit=async()=>{
    await form.events.submit({preventDefault(){}});
    return JSON.parse(requests.findLast(r=>r.options.method==='PATCH').options.body);
  };
  const payload=await submit();
  assert.equal(payload.traffic_reset_mode,'custom');assert.equal(payload.traffic_reset_day,15);
  ctx.openEditor({...schedule, ...payload});
  assert.equal(mode.value,'custom');assert.equal(day.value,15);
  mode.value='on_renewal';mode.events.change();
  get('field-billing_period').value='forever';get('field-billing_period').events.change();
  assert.match(preview(),/2027-01-01/);
  assert.equal((await submit()).traffic_reset_day,undefined);
  // Keep unsaved edits and move the preview forward when the Server crosses midnight.
  let midnight;
  ctx.remaining=1000;
  ctx.setTimeout=(fn,ms)=>{if(ms===1001)midnight=fn;else return setTimeout(fn,ms);};
  await ctx.loadNodes();
  ctx.openEditor(schedule);
  get('field-note').value='draft';
  midnight();
  assert.match(preview(),/2027-01-27/);
  assert.doesNotMatch(preview(),/carries over/);
  assert.equal(get('field-note').value,'draft');
  ctx.setTimeout=setTimeout;
  delete ctx.remaining;
  // A manual reset is an independent, confirmed action. It must never submit
  // the editor's draft or apply an old confirmation to a different cycle.
  assert.match(html,/id="cancel-reset"[^>]*autofocus/);
  const current={...schedule, version:3, order_version:5};
  ctx.fixtures=[current];await ctx.loadNodes();
  ctx.openEditor(current);
  get('field-note').value='keep this draft';
  const openReset=get('reset-traffic').events.click;
  const confirmReset=get('confirm-reset');
  const cancelReset=get('cancel-reset');
  const guard={hostname:current.hostname,version:3,order_version:5,boundary:1795737600};
  const state={...guard,sent:280560000000,recv:48000000000,next_reset:'2026-12-27'};
  const writes=[];
  let resolveWrite;
  ctx.adminFetch=async(route,options)=>{
    assert.equal(route,'nodes/2/traffic-reset');
    if (!options) return state;
    assert.equal(options.method,'POST');
    writes.push(JSON.parse(options.body));
    return new Promise(resolve=>{resolveWrite=resolve;});
  };
  await openReset();
  assert.equal(get('reset-usage').textContent,'328.56 GB');
  assert.equal(get('reset-next').textContent,state.next_reset);
  cancelReset.events.click();
  await confirmReset.events.click();
  assert.equal(writes.length,0);
  await openReset();
  const saving=confirmReset.events.click();
  await confirmReset.events.click();
  assert(confirmReset.disabled && cancelReset.disabled);
  assert.deepEqual(writes,[guard]);
  resolveWrite({order_version:6});
  await saving;
  assert(!get('reset-dialog').open && get('editor').open);
  assert.equal(current.order_version,6);
  assert.equal(get('field-note').value,'keep this draft');
  await openReset();
  assert(confirmReset.disabled);
  assert.match(get('reset-status').textContent,/changed/);
  cancelReset.events.click();
  Object.assign(state,{order_version:6,sent:0,recv:0});
  await openReset();
  assert(confirmReset.disabled);
  assert.equal(get('reset-usage').textContent,'0 B');
  cancelReset.events.click();
  assert.deepEqual(writes,[guard]);
  // Hiding the summary must not overwrite the remembered currency. Choosing a
  // currency again explicitly restores visibility in the same authenticated save.
  const saved=[];
  ctx.adminFetch=async(route,options)=>{
    saved.push({route,...JSON.parse(options.body)});
    return {currency:'EUR',hidden:saved.at(-1).hidden,date:'2026-11-05',last_success:1};
  };
  ctx.showExchangeStatus({currency:'EUR',hidden:true});
  assert.equal(get('display-currency').value,'hidden');
  const costForm=get('cost-display-form');
  await costForm.events.submit({preventDefault(){},currentTarget:costForm});
  assert.deepEqual(saved[0],{route:'cost-display',hidden:true});
  get('display-currency').value='EUR';
  await costForm.events.submit({preventDefault(){},currentTarget:costForm});
  assert.deepEqual(saved[1],{route:'cost-display',currency:'EUR',hidden:false});
  assert.equal(get('display-currency').value,'EUR');
  assert.match(html, /<option value="hidden">Hidden<\/option>/);
  console.log('Admin checks passed: refresh, sorting, provider links, reset schedules, manual confirmation, duplicate prevention and draft preservation.');
})().catch(error=>{console.error(error);process.exitCode=1;});
