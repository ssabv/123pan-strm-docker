package app

// 公开邀请码注册页（/invite）与管理 SPA 共用同一套设计令牌与明暗主题。
// 邀请码管理已并入 index.html 的 #/invites，旧 /admin 地址重定向过去。
// 主题读取 localStorage('vp-theme')，缺省跟随系统。

const sharedHeadCSS = `
:root{
  --bg:#f5f5f7; --card:#ffffff; --line:rgba(0,0,0,.08); --text:#1d1d1f; --muted:#6e6e73; --tertiary:#8e8e93;
  --accent:#0071e3; --ok:#1e7e34; --danger:#c92a2a; --warn:#c2410c; --purple:#af52de;
  --input:rgba(255,255,255,.9); --hover:rgba(0,0,0,.03); --shadow:0 8px 32px rgba(31,38,135,.08);
  --ring:rgba(0,113,227,.12); --glass-bg:rgba(255,255,255,.7); --glass-border:rgba(255,255,255,.8);
  --btn-secondary-bg:rgba(120,120,128,.12); --divider:rgba(0,0,0,.06);
}
[data-theme="dark"]{
  --bg:#000000; --card:#1c1c1e; --line:rgba(255,255,255,.12); --text:#f5f5f7; --muted:#aeaeb2; --tertiary:#8e8e93;
  --accent:#0a84ff; --ok:#30d158; --danger:#ff453a; --warn:#ff9f0a; --purple:#bf5af2;
  --input:rgba(58,58,60,.8); --hover:rgba(255,255,255,.05); --shadow:0 8px 32px rgba(0,0,0,.35);
  --ring:rgba(10,132,255,.25); --glass-bg:rgba(40,40,42,.7); --glass-border:rgba(255,255,255,.1);
  --btn-secondary-bg:rgba(120,120,128,.2); --divider:rgba(255,255,255,.08);
}
*{box-sizing:border-box}
body{margin:0;min-height:100vh;background:var(--bg);color:var(--text);
  font:14px/1.6 -apple-system,BlinkMacSystemFont,"SF Pro Display","SF Pro Text","Helvetica Neue","PingFang SC","Microsoft YaHei",sans-serif;
  -webkit-font-smoothing:antialiased;position:relative;overflow-x:hidden;transition:background .3s ease,color .3s ease}
body::before,body::after{content:'';position:fixed;border-radius:50%;filter:blur(100px);pointer-events:none;z-index:0}
body::before{width:420px;height:420px;background:var(--accent);opacity:.10;top:-160px;right:-80px}
body::after{width:360px;height:360px;background:var(--purple);opacity:.08;bottom:-140px;left:-80px}
.hidden{display:none!important}
.hint{font-size:12px;color:var(--muted);margin-top:10px}

input,select,textarea{width:100%;background:var(--input);color:var(--text);border:1px solid var(--line);
  border-radius:12px;padding:12px 14px;font-size:14px;font-family:inherit;outline:none;
  transition:border-color .2s,box-shadow .2s,background .2s}
input:focus,select:focus,textarea:focus{border-color:var(--accent);box-shadow:0 0 0 3px var(--ring)}
input::placeholder,textarea::placeholder{color:var(--tertiary)}

button{font:inherit;cursor:pointer;border:0;border-radius:12px;font-weight:500;font-size:14px;padding:12px 18px;
  display:inline-flex;align-items:center;justify-content:center;gap:6px;letter-spacing:-.01em;
  transition:all .2s cubic-bezier(.4,0,.2,1)}
button:hover{transform:translateY(-1px)}
button:active{transform:translateY(0);opacity:.9}
button:disabled{opacity:.55;cursor:not-allowed;transform:none}
button.primary{background:#0066cc;color:#fff}
button.ghost{background:var(--btn-secondary-bg);color:var(--muted)}
button.ghost:hover{background:var(--hover);color:var(--text)}
button.danger{background:rgba(255,59,48,.12);color:var(--danger)}
button.danger:hover{background:rgba(255,59,48,.18)}
button.sm{padding:8px 14px;font-size:12px;border-radius:10px;height:36px}
button:focus-visible,input:focus-visible,select:focus-visible,textarea:focus-visible{outline:2px solid var(--accent);outline-offset:2px}
svg{flex-shrink:0}
.theme-toggle svg{width:18px;height:18px;display:block}
.pw-toggle svg{width:18px;height:18px;display:block}

.glass-card{background:var(--glass-bg);backdrop-filter:blur(40px) saturate(180%);-webkit-backdrop-filter:blur(40px) saturate(180%);
  border:1px solid var(--glass-border);border-radius:20px;box-shadow:var(--shadow)}

@media (prefers-reduced-motion: reduce){
  *,*::before,*::after{transition:none!important;animation:none!important}
}
@media (prefers-reduced-transparency: reduce){
  .glass-card,#toast,.theme-toggle{background:var(--card);backdrop-filter:none;-webkit-backdrop-filter:none}
}

.msg{margin-top:16px;padding:12px 14px;border-radius:12px;font-size:13px;display:none;white-space:pre-wrap}
.msg.err{display:block;background:rgba(255,59,48,.08);border:1px solid rgba(255,59,48,.28);color:var(--danger)}
.msg.ok{display:block;background:rgba(52,199,89,.08);border:1px solid rgba(52,199,89,.28);color:var(--ok)}

.theme-toggle{position:fixed;right:20px;top:20px;width:38px;height:38px;border-radius:12px;z-index:20;
  background:var(--glass-bg);border:1px solid var(--glass-border);backdrop-filter:blur(40px) saturate(180%);
  -webkit-backdrop-filter:blur(40px) saturate(180%);color:var(--text);display:flex;align-items:center;justify-content:center}
`

const themeBootJS = `
(function(){try{var t=localStorage.getItem('vp-theme')||(matchMedia('(prefers-color-scheme: dark)').matches?'dark':'light');document.documentElement.setAttribute('data-theme',t);}catch(e){}})();
`

const themeToggleJS = `
const moonSVG='<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 12.8A9 9 0 1 1 11.2 3 7 7 0 0 0 21 12.8z"/></svg>';
const sunSVG='<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"><circle cx="12" cy="12" r="4"/><path d="M12 2v2m0 16v2M4.9 4.9l1.4 1.4m11.4 11.4 1.4 1.4M2 12h2m16 0h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4"/></svg>';
const eyeSVG='<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7-10-7-10-7z"/><circle cx="12" cy="12" r="3"/></svg>';
const eyeOffSVG='<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 3l18 18M10.6 5.1A10.9 10.9 0 0 1 12 5c6.5 0 10 7 10 7a17.6 17.6 0 0 1-3.2 3.9M6.6 6.6A17.6 17.6 0 0 0 2 12s3.5 7 10 7a10.9 10.9 0 0 0 5.4-1.4"/><path d="M9.9 9.9a3 3 0 0 0 4.2 4.2"/></svg>';
function toggleTheme(){var cur=document.documentElement.getAttribute('data-theme')==='dark'?'light':'dark';document.documentElement.setAttribute('data-theme',cur);try{localStorage.setItem('vp-theme',cur);}catch(e){}renderThemeIcon();}
function renderThemeIcon(){var dark=document.documentElement.getAttribute('data-theme')==='dark';var b=document.getElementById('themeToggle');if(b)b.innerHTML=dark?sunSVG:moonSVG;}
`

const invitePageHTML = `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<link rel="icon" href="data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 24 24'%3E%3Crect width='24' height='24' rx='5' fill='%230071e3'/%3E%3Cpath d='M9 7l8 5-8 5z' fill='white'/%3E%3C/svg%3E">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>邀请码注册 · 私人影音库</title>
<style>` + sharedHeadCSS + `
body{display:flex;align-items:center;justify-content:center;padding:24px;position:relative;z-index:1}
.card{width:100%;max-width:460px;padding:30px}
.card-head{display:flex;align-items:center;gap:12px;margin-bottom:6px}
.card-icon{width:38px;height:38px;border-radius:12px;background:linear-gradient(135deg,var(--accent),var(--purple));
  display:flex;align-items:center;justify-content:center;color:#fff;flex-shrink:0}
h1{font-size:21px;font-weight:600;letter-spacing:-.02em;margin:0}
p.sub{margin:4px 0 22px;color:var(--muted);font-size:13px}
label{display:block;font-size:12px;font-weight:500;color:var(--muted);margin:14px 0 6px}
.field{position:relative}
.field input{padding-right:44px}
.pw-toggle{position:absolute;right:6px;top:50%;transform:translateY(-50%);width:34px;height:34px;background:transparent;color:var(--muted);font-size:15px}
.primary{width:100%;margin-top:20px;padding:13px 18px;font-weight:600}
.link{margin-top:14px;background:transparent;color:var(--accent);font-weight:500;font-size:13px;min-height:34px}
.kv{display:flex;justify-content:space-between;gap:12px;padding:9px 0;border-bottom:1px solid var(--divider);font-size:13px}
.kv:last-of-type{border-bottom:0}
.kv b{font-weight:600;word-break:break-all}
.copy-row{display:flex;gap:8px;margin-top:14px;flex-wrap:wrap}
.copy-row button{padding:8px 12px;font-size:13px}
</style>
<script>` + themeBootJS + `</script>
</head>
<body>
<button class="theme-toggle" id="themeToggle" title="切换主题" aria-label="切换浅色 / 深色主题" onclick="toggleTheme()"></button>
<div class="card glass-card">
  <div class="card-head">
    <div class="card-icon" aria-hidden="true">
      <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="11" width="18" height="11" rx="2"/><path d="M7 11V7a5 5 0 0 1 10 0v4"/></svg>
    </div>
    <h1>邀请码注册</h1>
  </div>
  <p class="sub">一条邀请码 = 一个独立 Emby 账号 + 你自己的 123 网盘。播放流量走你的账号，不与他人共用。</p>

  <div id="step1">
    <label for="code">邀请码</label>
    <input id="code" placeholder="EMBY-XXXX-XXXX-XXXX-XXXX" autocomplete="off" spellcheck="false" maxlength="25">
    <button class="primary" id="btnVerify">校验邀请码</button>
    <div class="hint">邀请码由管理员发放，明文只在你手里，服务器只保存哈希。</div>
  </div>

  <form id="step2" class="hidden" onsubmit="return false">
    <div id="codeInfo" class="hint"></div>
    <label for="embyUser">Emby 用户名</label>
    <input id="embyUser" placeholder="2~32 位中英文 / 数字 / 下划线" autocomplete="username" maxlength="32">
    <label for="embyPass">Emby 密码</label>
    <div class="field"><input id="embyPass" type="password" placeholder="至少 6 位" autocomplete="new-password">
      <button type="button" class="pw-toggle" data-target="embyPass" aria-label="显示密码"></button></div>
    <label for="panUser">你的 123 网盘账号</label>
    <input id="panUser" placeholder="手机号或邮箱" autocomplete="off" maxlength="64">
    <label for="panPass">你的 123 网盘密码</label>
    <div class="field"><input id="panPass" type="password" placeholder="仅加密保存在本机" autocomplete="new-password">
      <button type="button" class="pw-toggle" data-target="panPass" aria-label="显示密码"></button></div>
    <button class="primary" id="btnClaim">开通账号</button>
    <button class="link" id="btnBack" type="button">返回修改邀请码</button>
    <div class="hint">密码用 AES-256-GCM 加密后存本机，只用于播放时取直链，不会展示给他人。</div>
  </form>

  <div id="result" class="hidden"></div>
  <div id="msg" class="msg"></div>
</div>
<script>
` + themeToggleJS + `
const $ = id => document.getElementById(id);
const esc = s => String(s ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const msg = (text, type) => { const m = $('msg'); m.className = 'msg ' + (type || 'err'); m.textContent = text; };
let currentCode = '';

$('code').addEventListener('input', e => {
  e.target.value = e.target.value.toUpperCase().replace(/\s+/g, '');
});

document.querySelectorAll('.pw-toggle').forEach(btn => {
  btn.innerHTML = eyeSVG;
  btn.onclick = () => {
    const el = $(btn.dataset.target);
    const show = el.type === 'password';
    el.type = show ? 'text' : 'password';
    btn.innerHTML = show ? eyeOffSVG : eyeSVG;
  };
});

$('btnVerify').onclick = async () => {
  const code = $('code').value.trim();
  if (!code) { msg('请输入邀请码'); $('code').focus(); return; }
  const btn = $('btnVerify'); btn.disabled = true; btn.textContent = '校验中…';
  try {
    const r = await fetch('/api/invite/verify', {method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify({code})});
    const d = await r.json();
    if (!d.ok) { msg(d.error || '邀请码不可用'); return; }
    currentCode = code;
    $('step1').classList.add('hidden');
    $('step2').classList.remove('hidden');
    $('msg').className = 'msg';
    const expire = d.permanent ? '永久有效' : ('到期时间 ' + new Date(d.expires_at * 1000).toLocaleString());
    $('codeInfo').textContent = '邀请码有效 · ' + expire;
    $('embyUser').focus();
  } catch (e) { msg('网络异常：' + e.message); }
  finally { btn.disabled = false; btn.textContent = '校验邀请码'; }
};

$('btnBack').onclick = () => {
  $('step2').classList.add('hidden');
  $('step1').classList.remove('hidden');
  $('code').focus();
};

$('btnClaim').onclick = async () => {
  const body = {
    code: currentCode,
    emby_username: $('embyUser').value.trim(),
    emby_password: $('embyPass').value,
    pan_username: $('panUser').value.trim(),
    pan_password: $('panPass').value
  };
  if (!body.emby_username) { msg('请填写 Emby 用户名'); $('embyUser').focus(); return; }
  if (body.emby_username.length < 2 || body.emby_username.length > 32) { msg('Emby 用户名需 2~32 位'); $('embyUser').focus(); return; }
  if (body.emby_password.length < 6) { msg('Emby 密码至少 6 位'); $('embyPass').focus(); return; }
  if (!body.pan_username || !body.pan_password) { msg('请填写你自己的 123 网盘账号和密码'); $('panUser').focus(); return; }

  const btn = $('btnClaim'); btn.disabled = true; btn.textContent = '校验网盘并开户中…';
  msg('正在校验网盘并创建账号，请稍候…', 'ok');
  try {
    const r = await fetch('/api/invite/claim', {method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify(body)});
    const d = await r.json();
    if (!d.ok) { msg(d.error || '开通失败'); return; }
    $('step2').classList.add('hidden');
    $('msg').className = 'msg';
    $('result').classList.remove('hidden');
    const expire = d.permanent ? '永久' : new Date(d.expires_at * 1000).toLocaleDateString();
    $('result').innerHTML =
      '<div class="msg ok" style="display:block">开通成功</div>' +
      '<div style="margin-top:14px">' +
      '<div class="kv"><span>Emby 地址</span><b>' + esc(d.emby_server) + '</b></div>' +
      '<div class="kv"><span>用户名</span><b>' + esc(d.username) + '</b></div>' +
      '<div class="kv"><span>有效期</span><b>' + expire + '</b></div>' +
      '</div>' +
      '<div class="copy-row">' +
      '<button type="button" class="ghost" id="copyAddr">复制地址</button>' +
      '<button type="button" class="ghost" id="copyUser">复制用户名</button>' +
      '<button type="button" class="ghost" id="again">再注册一个</button>' +
      '</div>' +
      '<div class="hint">用上面的用户名和你刚设置的密码登录。若客户端提示无权限，请联系管理员确认媒体库已授权。</div>';
    $('copyAddr').onclick = () => copyText(d.emby_server);
    $('copyUser').onclick = () => copyText(d.username);
    $('again').onclick = () => location.reload();
  } catch (e) { msg('网络异常：' + e.message); }
  finally { btn.disabled = false; btn.textContent = '开通账号'; }
};

async function copyText(t) {
  try { await navigator.clipboard.writeText(t); toast('已复制'); return; } catch (e) {}
  const ta = document.createElement('textarea');
  ta.value = t; ta.style.position = 'fixed'; ta.style.opacity = '0';
  document.body.appendChild(ta); ta.select();
  try { document.execCommand('copy'); toast('已复制'); } catch (e) { toast('复制失败，请手动选择'); }
  ta.remove();
}
function toast(t){ var m=$('msg'); m.className='msg ok'; m.textContent=t; }
renderThemeIcon();
</script>
</body>
</html>`

// 首次设置管理员页：全新安装（无任何管理员凭据来源）打开管理页时显示。
const adminSetupPageHTML = `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<link rel="icon" href="data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 24 24'%3E%3Crect width='24' height='24' rx='5' fill='%230071e3'/%3E%3Cpath d='M9 7l8 5-8 5z' fill='white'/%3E%3C/svg%3E">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>首次设置管理员 · 123 秒传 STRM</title>
<style>` + sharedHeadCSS + `
body{display:flex;align-items:center;justify-content:center;padding:24px;position:relative;z-index:1}
.card{width:100%;max-width:460px;padding:30px}
h1{font-size:21px;font-weight:600;letter-spacing:-.02em;margin:0}
p.sub{margin:6px 0 22px;color:var(--muted);font-size:13px}
label{display:block;font-size:12px;font-weight:500;color:var(--muted);margin:14px 0 6px}
.primary{width:100%;margin-top:20px;padding:13px 18px;font-weight:600}
</style>
<script>` + themeBootJS + `</script>
</head>
<body>
<button class="theme-toggle" id="themeToggle" title="切换主题" aria-label="切换浅色 / 深色主题" onclick="toggleTheme()"></button>
<div class="card glass-card">
  <h1>首次设置管理员</h1>
  <p class="sub">这是全新安装，请设置管理员账号密码。设置后用它登录管理页；请勿把未设置的管理端口暴露到公网。</p>
  <form id="setupForm" onsubmit="return false">
    <label for="username">管理员用户名</label>
    <input id="username" value="admin" autocomplete="username" maxlength="32" spellcheck="false">
    <label for="password">管理员密码</label>
    <input id="password" type="password" placeholder="至少 8 位" autocomplete="new-password" maxlength="128">
    <label for="password2">再次输入密码</label>
    <input id="password2" type="password" placeholder="与上面一致" autocomplete="new-password" maxlength="128">
    <button class="primary" id="btnSetup">设置并前往登录</button>
  </form>
  <div id="msg" class="msg"></div>
</div>
<script>
` + themeToggleJS + `
const $ = id => document.getElementById(id);
const msg = (text, type) => { const m = $('msg'); m.className = 'msg ' + (type || 'err'); m.textContent = text; };
$('btnSetup').onclick = async () => {
  const username = $('username').value.trim() || 'admin';
  const password = $('password').value;
  if (password.length < 8) { msg('密码至少 8 位'); $('password').focus(); return; }
  if (password !== $('password2').value) { msg('两次输入的密码不一致'); $('password2').focus(); return; }
  const btn = $('btnSetup'); btn.disabled = true; btn.textContent = '设置中…';
  try {
    const r = await fetch('/api/admin/setup', {method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify({username, password})});
    const d = await r.json();
    if (!d.ok) { msg(d.error || '设置失败'); btn.disabled = false; btn.textContent = '设置并前往登录'; return; }
    msg('设置成功，正在前往登录…', 'ok');
    setTimeout(() => { location.href = '/'; }, 600);
  } catch (e) { msg('网络异常：' + e.message); btn.disabled = false; btn.textContent = '设置并前往登录'; }
};
renderThemeIcon();
</script>
</body>
</html>`
