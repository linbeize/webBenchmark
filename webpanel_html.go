package main

const panelHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>webBenchmark panel</title>
<style>
 :root{color-scheme:dark}
 *{box-sizing:border-box}
 body{font:14px/1.5 system-ui,Segoe UI,Arial,sans-serif;margin:0;background:#0f1115;color:#e6e6e6}
 header{padding:14px 20px;background:#171a21;border-bottom:1px solid #262b35;display:flex;align-items:center;gap:14px;flex-wrap:wrap}
 header h1{margin:0;font-size:16px;font-weight:600}
 header .target{color:#8aa0c8;font-size:12px;word-break:break-all;flex:1;min-width:160px}
 header .state{font-size:12px;padding:3px 10px;border-radius:999px;background:#262b35;color:#8a94a6}
 header .state.on{background:#13351c;color:#5fd07a}
 main{padding:20px;max-width:1000px;margin:0 auto}
 .grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(140px,1fr));gap:12px;margin-bottom:18px}
 .card{background:#171a21;border:1px solid #262b35;border-radius:8px;padding:12px 14px}
 .card .k{color:#8a94a6;font-size:11px;text-transform:uppercase;letter-spacing:.04em}
 .card .v{font-size:19px;font-weight:600;margin-top:4px}
 .card .v small{font-size:11px;color:#8a94a6;font-weight:400}
 fieldset{background:#171a21;border:1px solid #262b35;border-radius:8px;padding:14px 16px;margin-bottom:16px}
 legend{color:#8a94a6;padding:0 6px}
 .fields{display:grid;grid-template-columns:repeat(auto-fit,minmax(230px,1fr));gap:10px 18px}
 .f{display:flex;flex-direction:column;gap:3px}
 .f.wide{grid-column:1/-1}
 label{color:#b7c0cf;font-size:12px}
 input,select,textarea{background:#0f1115;border:1px solid #39404d;color:#e6e6e6;border-radius:6px;padding:6px 8px;font:inherit;width:100%}
 textarea{resize:vertical;min-height:52px;font-family:ui-monospace,Consolas,monospace;font-size:12px}
 .check{flex-direction:row;align-items:center;gap:8px}
 .check input{width:auto}
 .row{margin-top:12px;display:flex;align-items:center;gap:10px;flex-wrap:wrap}
 button{background:#2d6cdf;color:#fff;border:0;border-radius:6px;padding:9px 18px;cursor:pointer;font-size:13px;font-weight:600}
 button:hover{background:#3b7bef}
 button:disabled{background:#2a3242;color:#5a6474;cursor:not-allowed}
 button.stop{background:#c0392b}
 button.stop:hover{background:#d54433}
 button.ghost{background:#262b35;font-weight:400}
 button.ghost:hover{background:#313947}
 .hint{color:#6f7888;font-size:12px}
 .err{color:#ff8a80;min-height:18px;font-size:12px;margin-top:8px}
 table{width:100%;border-collapse:collapse;font-size:12px;font-variant-numeric:tabular-nums}
 th,td{text-align:right;padding:4px 10px;border-bottom:1px solid #20242e}
 th{color:#8a94a6;font-weight:500}
 td:first-child,th:first-child{text-align:left}
 .mono{font-family:ui-monospace,Consolas,monospace}
 [hidden]{display:none!important}
</style>
</head>
<body>
<header>
 <h1>webBenchmark</h1>
 <div class="target" id="target">—</div>
 <span class="state" id="state">idle</span>
</header>

<main id="login" hidden>
 <fieldset style="max-width:420px">
  <legend>Login</legend>
  <form class="f" id="login_form">
   <label for="token_in">Access token (printed in the terminal at startup)</label>
   <input type="password" id="token_in" placeholder="paste token" autocomplete="off">
   <div class="row"><button>Log in</button></div>
   <div class="err" id="login_msg"></div>
  </form>
 </fieldset>
</main>

<main id="panel" hidden>
 <div class="grid">
  <div class="card"><div class="k">Now</div><div class="v" id="now">0B/s</div></div>
  <div class="card"><div class="k">Average</div><div class="v" id="avg">0B/s</div></div>
  <div class="card"><div class="k">Downloaded</div><div class="v" id="bytes">0B</div></div>
  <div class="card"><div class="k">Requests</div><div class="v" id="req">0</div></div>
  <div class="card"><div class="k">Failed</div><div class="v" id="failed">0 <small id="failbd"></small></div></div>
  <div class="card"><div class="k">Concurrency</div><div class="v" id="conc">0 <small id="phase"></small></div></div>
  <div class="card"><div class="k">Elapsed</div><div class="v" id="elapsed">0s</div></div>
  <div class="card"><div class="k">Peak</div><div class="v" id="peak">—</div></div>
  <div class="card"><div class="k">Client CPU</div><div class="v" id="cpu">—</div></div>
  <div class="card"><div class="k">Memory</div><div class="v" id="memc">—</div></div>
 </div>

 <fieldset id="rampbox" hidden>
  <legend>Auto-ramp</legend>
  <table><thead><tr><th>conc</th><th>rate</th><th>per-conn</th><th>vs peak</th><th>failed</th></tr></thead>
  <tbody id="ramp"></tbody></table>
 </fieldset>

 <fieldset>
  <legend>Target &amp; options</legend>
  <div class="fields">
   <div class="f wide"><label for="f_target">Target URL</label><input id="f_target" placeholder="https://example.com"></div>
   <div class="f"><label for="f_conc">Concurrency (0 = auto ramp)</label><input id="f_conc" type="number" min="0" value="0"></div>
   <div class="f"><label for="f_proto">Protocol</label><select id="f_proto"><option value="http1">http1</option><option value="http2">http2</option><option value="http3">http3 (QUIC)</option></select></div>
   <div class="f"><label for="f_family">IP family</label><select id="f_family"><option value="4">IPv4</option><option value="6">IPv6</option><option value="any">any</option></select></div>
   <div class="f"><label for="f_timeout">Idle timeout (s, 0 = off)</label><input id="f_timeout" type="number" min="0" value="30"></div>
   <div class="f wide"><label for="f_referer">Referer (optional)</label><input id="f_referer" placeholder="defaults to the target"></div>
   <div class="f"><label for="f_rate">Speed limit (e.g. 10MB, blank = none)</label><input id="f_rate"></div>
   <div class="f"><label for="f_max">Traffic cap (e.g. 1GB, blank = none)</label><input id="f_max"></div>
   <div class="f"><label for="f_ips">Custom IPs (comma separated)</label><input id="f_ips" placeholder="10.0.0.1,10.0.0.2"></div>
   <div class="f"><label for="f_country">X-Forwarded country</label><input id="f_country" value="cn"></div>
   <div class="f wide"><label for="f_headers">Custom headers (one key:value per line)</label><textarea id="f_headers" placeholder="X-Token:abc"></textarea></div>
   <div class="f wide"><label for="f_post">POST body (optional)</label><textarea id="f_post"></textarea></div>
   <div class="f"><label for="f_randsize">Random POST size (bytes)</label><input id="f_randsize" type="number" min="0" value="1024"></div>
   <div class="f check"><input type="checkbox" id="f_raw"><label for="f_raw">raw socket mode (http1 only)</label></div>
   <div class="f check"><input type="checkbox" id="f_xff" checked><label for="f_xff">randomize X-Forwarded-For</label></div>
   <div class="f check"><input type="checkbox" id="f_spoof"><label for="f_spoof">spoof all proxy headers</label></div>
   <div class="f check"><input type="checkbox" id="f_noreuse"><label for="f_noreuse">new connection per request</label></div>
   <div class="f check"><input type="checkbox" id="f_randpost"><label for="f_randpost">random POST body</label></div>
  </div>
  <div class="row">
   <button id="start">Start benchmark</button>
   <button class="stop" id="stop" disabled>Stop</button>
   <span class="hint" id="probe"></span>
  </div>
  <div class="err" id="msg"></div>
 </fieldset>

 <fieldset>
  <legend>Live limits (while running)</legend>
  <div class="fields">
   <div class="f"><label for="l_rate">Speed limit <span class="hint" id="rate_now"></span></label><input id="l_rate" placeholder="10MB or blank"></div>
   <div class="f"><label for="l_max">Traffic cap <span class="hint" id="max_now"></span></label><input id="l_max" placeholder="1GB or blank"></div>
  </div>
  <div class="row"><button class="ghost" id="applylimit" disabled>Apply now</button></div>
  <div class="err" id="limitmsg"></div>
 </fieldset>

 <div class="hint" id="lasterr" style="margin-top:4px"></div>
</main>

<script>
const $ = id => document.getElementById(id);
let prefilled = false;
function show(ok){ $('login').hidden = ok; $('panel').hidden = !ok; }
function v(id){ return $(id).value.trim(); }

async function login(token){
 const msg = $('login_msg'); msg.textContent='';
 try{
  const r = await fetch('api/login',{method:'POST',body:new URLSearchParams({token})});
  if(!r.ok){ show(false); msg.textContent = await r.text(); return; }
  $('token_in').value=''; await refresh();
 }catch(e){ msg.textContent = 'request failed'; }
}

function fillForm(c){
 $('f_target').value=c.target||''; $('f_conc').value=c.conc||0;
 $('f_proto').value=c.proto||'http1'; $('f_family').value=c.family||'4';
 $('f_timeout').value=c.timeout; $('f_referer').value=c.referer||'';
 $('f_rate').value=c.maxRate||''; $('f_max').value=c.maxBytes||'';
 $('f_ips').value=c.ips||''; $('f_country').value=c.country||'cn';
 $('f_headers').value=c.headers||''; $('f_post').value=c.post||'';
 $('f_randsize').value=c.randSize; $('f_raw').checked=!!c.raw;
 $('f_xff').checked=!!c.xff; $('f_spoof').checked=!!c.spoof;
 $('f_noreuse').checked=!!c.noReuse; $('f_randpost').checked=!!c.randPost;
}

function render(d){
 show(true);
 if(!prefilled){ fillForm(d.config); prefilled=true; }
 $('target').textContent = d.target || '(no target set — configure below and Start)';
 $('state').textContent = d.running ? 'running' : 'idle';
 $('state').className = 'state' + (d.running?' on':'');
 $('now').textContent=d.nowRateText; $('avg').textContent=d.avgRateText;
 $('bytes').textContent=d.bytesText;
 $('req').textContent = d.raw ? (d.rawSent+' sent') : d.requests;
 $('failed').textContent=d.failed;
 let bd=[]; if(d.timedOut)bd.push('timeout:'+d.timedOut); if(d.rejected)bd.push('rejected:'+d.rejected);
 $('failbd').textContent = bd.length?'('+bd.join(',')+')':'';
 $('conc').textContent=d.conc;
 $('phase').textContent=(d.isAuto?'auto ':'')+(d.phase||'')+(d.capHit?' · capped':'');
 $('elapsed').textContent=Math.round(d.elapsed)+'s';
 $('peak').innerHTML = d.best>0 ? d.bestText.replace('/s','')+'<small>/s @'+d.peakAt+'</small>' : '—';
 $('cpu').innerHTML = (d.procCPU<0?'n/a':d.procCPU.toFixed(0)+'%')+' <small>proc / '+d.busyCPU.toFixed(0)+'% host</small>';
 $('memc').innerHTML = d.rss.toFixed(0)+'<small>MB rss / '+d.memPct.toFixed(0)+'% sys</small>';
 $('rate_now').textContent='now: '+d.rateText; $('max_now').textContent='now: '+d.maxText;
 $('lasterr').textContent = d.lastError ? ('last error: '+d.lastError) : '';
 $('probe').textContent = d.probe || '';

 const steps=d.steps||[];
 $('rampbox').hidden = steps.length===0;
 $('ramp').innerHTML = steps.map(s=>'<tr><td>'+s.conc+'</td><td class="mono">'+s.rateText+'</td><td class="mono">'+s.perConn+'</td><td class="mono">'+(s.hasGain?(s.gain>=0?'+':'')+(s.gain*100).toFixed(1)+'%':'—')+'</td><td>'+(s.failed||'')+'</td></tr>').join('');

 $('start').disabled = d.running;
 $('stop').disabled = !d.running;
 $('applylimit').disabled = !d.running;
 ['f_target','f_conc','f_proto','f_family','f_timeout','f_referer','f_rate','f_max','f_ips','f_country','f_headers','f_post','f_randsize','f_raw','f_xff','f_spoof','f_noreuse','f_randpost'].forEach(id=>$(id).disabled=d.running);
}

async function refresh(){
 try{
  const r = await fetch('api/status');
  if(r.status===401){ show(false); return; }
  render(await r.json());
 }catch(e){}
}

async function start(){
 const msg=$('msg'); msg.textContent='';
 const b=new URLSearchParams();
 b.set('target',v('f_target')); b.set('conc',v('f_conc')); b.set('proto',v('f_proto'));
 b.set('family',v('f_family')); b.set('timeout',v('f_timeout')); b.set('referer',v('f_referer'));
 b.set('maxRate',v('f_rate')); b.set('maxBytes',v('f_max')); b.set('ips',v('f_ips'));
 b.set('country',v('f_country')); b.set('headers',$('f_headers').value); b.set('post',$('f_post').value);
 b.set('randSize',v('f_randsize'));
 [['raw','f_raw'],['xff','f_xff'],['spoof','f_spoof'],['noReuse','f_noreuse'],['randPost','f_randpost']].forEach(([k,id])=>{ if($(id).checked) b.set(k,'on'); });
 try{
  const r=await fetch('api/start',{method:'POST',body:b});
  if(!r.ok){ msg.textContent=await r.text(); return; }
  render(await r.json());
 }catch(e){ msg.textContent='request failed'; }
}

async function stop(){
 try{ await fetch('api/stop',{method:'POST'}); refresh(); }catch(e){}
}

async function applyLimit(){
 const msg=$('limitmsg'); msg.textContent='';
 const b=new URLSearchParams(); b.set('rate',v('l_rate')); b.set('max',v('l_max'));
 try{
  const r=await fetch('api/limit',{method:'POST',body:b});
  if(!r.ok){ msg.textContent=await r.text(); return; }
  $('l_rate').value=''; $('l_max').value=''; refresh();
 }catch(e){ msg.textContent='request failed'; }
}

$('login_form').addEventListener('submit',e=>{e.preventDefault();login(v('token_in'));});
$('start').addEventListener('click',start);
$('stop').addEventListener('click',stop);
$('applylimit').addEventListener('click',applyLimit);

const linked=new URLSearchParams(location.hash.slice(1)).get('token');
if(linked){ history.replaceState(null,'',location.pathname); login(linked); } else { refresh(); }
setInterval(()=>{ if(!$('panel').hidden) refresh(); },1000);
</script>
</body>
</html>`
