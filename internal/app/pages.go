package app

// 公开邀请码注册页（/invite）与管理 SPA 共用同一套设计令牌与明暗主题。
// 邀请码管理已并入 index.html 的 #/invites，旧 /admin 地址重定向过去。
// 主题读取 localStorage('vp-theme')，缺省跟随系统。

const sharedHeadCSS = `
:root{
  --bg:#f5f5f7; --glass-bg:rgba(255,255,255,.7); --glass-border:rgba(255,255,255,.8);
  --glass-shadow:0 8px 32px rgba(31,38,135,.08); --blur:blur(40px) saturate(180%);
  --text:#1d1d1f; --muted:#6e6e73; --tertiary:#8e8e93;
  --accent:#0071e3; --accent-btn:#0066cc; --accent-btn-hover:#0066cc; --accent-soft:rgba(0,113,227,.1);
  --ok:#1e7e34; --ok-soft:rgba(30,126,52,.12); --ok-border:rgba(30,126,52,.24);
  --danger:#c92a2a; --danger-soft:rgba(201,42,42,.1); --danger-border:rgba(201,42,42,.24);
  --warn:#c2410c; --warn-soft:rgba(194,65,12,.12); --purple:#af52de; --ring:rgba(0,113,227,.12);
  --line:rgba(0,0,0,.08); --line-strong:rgba(0,0,0,.1);
  --input-bg:rgba(255,255,255,.9); --btn-2:rgba(120,120,128,.12);
  --orb-1:rgba(0,113,227,.12); --orb-2:rgba(175,82,222,.1); --orb-3:rgba(52,199,89,.08);
}
[data-theme="dark"]{
  --bg:#000000; --glass-bg:rgba(40,40,42,.7); --glass-border:rgba(255,255,255,.1);
  --glass-shadow:0 8px 32px rgba(0,0,0,.35);
  --text:#f5f5f7; --muted:#aeaeb2; --tertiary:#8e8e93;
  --accent:#0a84ff; --accent-btn:#0066cc; --accent-btn-hover:#0066cc; --accent-soft:rgba(10,132,255,.14);
  --ok:#30d158; --ok-soft:rgba(48,209,88,.14); --ok-border:rgba(48,209,88,.24);
  --danger:#ff453a; --danger-soft:rgba(255,69,58,.14); --danger-border:rgba(255,69,58,.24);
  --warn:#ff9f0a; --warn-soft:rgba(255,159,10,.14); --purple:#bf5af2; --ring:rgba(10,132,255,.25);
  --line:rgba(255,255,255,.1); --line-strong:rgba(255,255,255,.14);
  --input-bg:rgba(58,58,60,.8); --btn-2:rgba(120,120,128,.24);
  --orb-1:rgba(10,132,255,.18); --orb-2:rgba(191,90,242,.14); --orb-3:rgba(48,209,88,.1);
}
*{box-sizing:border-box}
body{margin:0;min-height:100vh;background:var(--bg);color:var(--text);
  font:14px/1.55 -apple-system,BlinkMacSystemFont,"SF Pro Display","SF Pro Text","Helvetica Neue","PingFang SC","Microsoft YaHei",sans-serif;
  -webkit-font-smoothing:antialiased;transition:background .5s ease,color .5s ease;overflow-x:hidden}
.bg-orbs{position:fixed;inset:0;pointer-events:none;z-index:0;overflow:hidden}
.orb{position:absolute;border-radius:50%;filter:blur(100px);animation:float 25s ease-in-out infinite}
.orb-1{width:500px;height:500px;background:var(--orb-1);top:-200px;right:-100px}
.orb-2{width:400px;height:400px;background:var(--orb-2);bottom:-150px;left:-100px;animation-delay:-8s}
.orb-3{width:350px;height:350px;background:var(--orb-3);top:50%;left:40%;animation-delay:-16s}
@keyframes float{
  0%,100%{transform:translate(0,0) scale(1)}
  33%{transform:translate(30px,-40px) scale(1.05)}
  66%{transform:translate(-20px,30px) scale(.97)}
}
.hidden{display:none!important}
.hint{font-size:12px;color:var(--tertiary);margin-top:10px;line-height:1.6}

input,select,textarea{width:100%;background:var(--input-bg);color:var(--text);border:1px solid var(--line-strong);
  border-radius:12px;padding:9px 12px;font-size:13.5px;font-family:inherit;outline:none;
  transition:border-color .2s,box-shadow .2s,background .2s;-webkit-appearance:none}
input:focus,select:focus,textarea:focus{border-color:var(--accent);box-shadow:0 0 0 3px var(--ring)}
input::placeholder,textarea::placeholder{color:var(--tertiary)}

button{font:inherit;cursor:pointer;border:1px solid transparent;border-radius:12px;font-weight:550;font-size:13px;padding:9px 15px;
  display:inline-flex;align-items:center;justify-content:center;gap:6px;
  transition:all .2s cubic-bezier(.4,0,.2,1)}
button:hover{transform:translateY(-1px)}
button:active{transform:translateY(0);opacity:.9}
button:disabled{opacity:.5;cursor:not-allowed;transform:none}
button.primary{background:var(--accent-btn);color:#fff;box-shadow:0 4px 14px rgba(0,102,204,.22)}
button.primary:hover{background:var(--accent-btn-hover)}
button.ghost{background:var(--btn-2);border-color:transparent;color:var(--muted)}
button.ghost:hover{background:var(--accent-soft);color:var(--text)}
button.danger{background:var(--danger-soft);color:var(--danger)}
button.sm{padding:6px 11px;font-size:12px;border-radius:10px}
button:focus-visible,input:focus-visible,select:focus-visible,textarea:focus-visible{outline:2px solid var(--accent);outline-offset:2px}
svg{flex-shrink:0}
.theme-toggle svg{width:16px;height:16px;display:block}
.pw-toggle svg{width:16px;height:16px;display:block}

.glass-card{background:var(--glass-bg);border:1px solid var(--glass-border);border-radius:20px;
  box-shadow:var(--glass-shadow);backdrop-filter:var(--blur);-webkit-backdrop-filter:var(--blur)}

@media (prefers-reduced-motion: reduce){
  *,*::before,*::after{transition:none!important;animation:none!important}
}

.msg{margin-top:16px;padding:11px 13px;border-radius:12px;font-size:13px;display:none;white-space:pre-wrap;line-height:1.6}
.msg.err{display:block;background:var(--danger-soft);border:1px solid var(--danger-border);color:var(--danger)}
.msg.ok{display:block;background:var(--ok-soft);border:1px solid var(--ok-border);color:var(--ok)}

.theme-toggle{position:fixed;right:20px;top:20px;width:36px;height:36px;border-radius:12px;z-index:20;padding:0;
  background:var(--glass-bg);border:1px solid var(--glass-border);box-shadow:var(--glass-shadow);
  backdrop-filter:var(--blur);-webkit-backdrop-filter:var(--blur);
  color:var(--muted);display:flex;align-items:center;justify-content:center}
.theme-toggle:hover{color:var(--text);transform:translateY(-1px)}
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
<link rel="icon" href="data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 24 24'%3E%3Crect width='24' height='24' rx='6' fill='%230071e3'/%3E%3Cpath d='M8 7.5l8 4.5-8 4.5z' fill='white'/%3E%3C/svg%3E">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>邀请码注册 · 私人影音库</title>
<style>` + sharedHeadCSS + `
body{display:flex;align-items:center;justify-content:center;padding:24px}
.card{width:100%;max-width:440px;padding:28px;position:relative;z-index:1}
.card-head{display:flex;align-items:center;gap:12px;margin-bottom:6px}
.card-icon{width:36px;height:36px;border-radius:12px;background:linear-gradient(135deg,var(--accent),var(--purple));
  box-shadow:0 4px 14px rgba(0,113,227,.25);
  display:flex;align-items:center;justify-content:center;color:#fff;flex-shrink:0}
h1{font-size:20px;font-weight:680;letter-spacing:-.02em;margin:0}
p.sub{margin:6px 0 20px;color:var(--muted);font-size:13px;line-height:1.6}
label{display:block;font-size:12px;font-weight:550;color:var(--muted);margin:14px 0 6px}
.field{position:relative}
.field input{padding-right:42px}
.pw-toggle{position:absolute;right:5px;top:50%;transform:translateY(-50%);width:32px;height:32px;padding:0;background:transparent;border:0;color:var(--tertiary)}
.pw-toggle:hover{color:var(--muted)}
.primary{width:100%;margin-top:20px;padding:11px 18px;font-weight:600}
.link{margin-top:12px;background:transparent;border:0;color:var(--accent);font-weight:550;font-size:13px;min-height:34px;box-shadow:none}
.link:hover{background:var(--accent-soft)}
.kv{display:flex;justify-content:space-between;gap:12px;padding:9px 0;border-bottom:1px solid var(--line);font-size:13px}
.kv:last-of-type{border-bottom:0}
.kv span{color:var(--muted)}
.kv b{font-weight:600;word-break:break-all}
.copy-row{display:flex;gap:8px;margin-top:14px;flex-wrap:wrap}
.copy-row button{padding:7px 12px;font-size:12.5px}
@media (max-width:520px){
  body{padding:16px;align-items:flex-start;padding-top:64px}
  .card{padding:20px}
  input{font-size:16px}
  .theme-toggle{right:16px;top:14px}
}
</style>
<script>` + themeBootJS + `</script>
</head>
<body>
<div class="bg-orbs" aria-hidden="true"><div class="orb orb-1"></div><div class="orb orb-2"></div><div class="orb orb-3"></div></div>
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
