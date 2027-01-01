/* 页面顶部的公告条。内容登录后从 /api/v1/notice 取，不依赖 React：面板自己的路由和弹窗都不用知道它的存在。 */
(function(){
  var CFG = { temps: [], pin: null };              /* temps 只含已到发布时间的；未发布的不下发 */
  var LOADED = '', LOADED_AT = 0;                  /* 用哪个登录取的、什么时候取的 */
  var ID = 'fn-notice-bar', STYLE_ID = 'fn-notice-style';
  var SKEW = 0;                                    /* 用服务器时间判断下线，不信用户电脑的钟 */
  /* 收起状态存 cookie：面板退出登录会 localStorage.clear()，存那里每次重新登录都会弹开 */
  var K_TEMP = 'fluxNoticeTemp';                   /* 收起时看过的临时公告 [id:rev]；出现不在其中的就重新展开 */
  var K_PIN = 'fluxNoticePin';                     /* '1' = 常驻正展开着，默认收起 */
  var K_SEEN = 'fluxNoticePinSeen';                /* 看过的常驻版本，不同则标「有更新」 */
  var CSS = 'html.fn-notice-on #root > div{margin-top:var(--fn-h,0px)}'
    /* 面板里层也按整屏高度排，必须一起减高，否则多出一条外层滚动条 */
    + 'html.fn-notice-on #root > div.fn-h-screen,html.fn-notice-on #root .h-screen{height:calc(100vh - var(--fn-h,0px))}'
    + 'html.fn-notice-on #root,html.fn-notice-on #root > div.fn-h-screen,html.fn-notice-on #root .min-h-screen{min-height:calc(100vh - var(--fn-h,0px))}'
    /* 高于页面内容(≤40)，低于面板弹窗(50)和提示消息：盖住弹窗会让租客点不到输入框 */
    + '#fn-notice-bar{position:fixed;top:0;left:0;right:0;z-index:45;display:flex;flex-direction:column;height:var(--fn-h,auto);max-height:50vh;overflow:hidden;'
    + 'box-shadow:0 1px 3px rgba(15,23,42,.06);'
    + 'font:13px/1.6 var(--ft-font,-apple-system,BlinkMacSystemFont,"Segoe UI","PingFang SC","Microsoft YaHei",sans-serif)}'
    /* 整个页面的位移都按 --fn-h 算，只给它一个过渡，公告栏和页面就一起动 */
    + 'html.fn-anim{transition:--fn-h .18s ease}html.fn-anim #fn-notice-bar .fn-bd{overflow:hidden}'
    + '#fn-notice-bar .fn-t{--n-bg:#fff7ed;--n-line:#fed7aa;--n-text:#57402f;--n-title:#7c2d12;--n-acc:#c2410c;--n-tag:#c2410c;--n-hover:#ffedd5}'
    + '#fn-notice-bar .fn-p{--n-bg:#eef2ff;--n-line:#d9defc;--n-text:#334155;--n-title:#1e1b4b;--n-acc:#4f46e5;--n-tag:#4f46e5;--n-hover:#e0e7ff}'
    + 'html.dark #fn-notice-bar .fn-t{--n-bg:#2a1b10;--n-line:#54341a;--n-text:#e3d5c8;--n-title:#ffedd5;--n-acc:#fdba74;--n-hover:#3a2614}'
    + 'html.dark #fn-notice-bar .fn-p{--n-bg:#1a1b2e;--n-line:#2e3050;--n-text:#cbd5e1;--n-title:#e0e7ff;--n-acc:#a5b4fc;--n-hover:#25274a}'
    + '#fn-notice-bar .fn-row{display:flex;flex:none}'
    + '#fn-notice-bar .fn-hd{display:flex;flex:1 1 0;min-width:0;align-items:center;gap:10px;height:40px;margin:0;padding:0 16px;'
    + 'border:0;border-bottom:1px solid var(--n-line);background:var(--n-bg);color:var(--n-text);font:inherit;text-align:left;cursor:pointer}'
    + '#fn-notice-bar .fn-t + .fn-hd{flex:0 1 auto;max-width:42%;border-left:1px solid var(--n-line)}'
    + '#fn-notice-bar .fn-hd.fn-open{border-bottom-color:transparent}'
    + '#fn-notice-bar .fn-hd:hover{background:var(--n-hover)}'
    + '#fn-notice-bar .fn-hd:focus-visible{outline:2px solid var(--n-acc);outline-offset:-2px}'
    + '#fn-notice-bar .fn-tag{flex:none;padding:0 8px;border-radius:6px;background:var(--n-tag);color:#fff;font-size:12px;line-height:20px;font-weight:600}'
    + '#fn-notice-bar .fn-sum{flex:0 1 auto;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;color:var(--n-title);font-weight:600}'
    + '#fn-notice-bar .fn-x{flex:none;font-size:12px}'
    + '#fn-notice-bar .fn-new{flex:none;padding:0 6px;border:1px solid var(--n-acc);border-radius:6px;color:var(--n-acc);font-size:12px;line-height:18px}'
    + '#fn-notice-bar .fn-act{flex:none;display:inline-flex;align-items:center;gap:5px;margin-left:auto;color:var(--n-acc);font-weight:600}'
    + '#fn-notice-bar .fn-act i{width:7px;height:7px;margin-top:-4px;border:solid currentColor;border-width:0 2px 2px 0;transform:rotate(45deg);transition:transform .18s ease}'
    + '#fn-notice-bar .fn-open .fn-act i{margin-top:3px;transform:rotate(-135deg)}'
    + '#fn-notice-bar .fn-bd{display:none;flex:0 1 auto;min-height:0;overflow:auto;overscroll-behavior:contain;padding:4px 16px 12px;'
    + 'background:var(--n-bg);color:var(--n-text);border-bottom:1px solid var(--n-line)}'
    + '#fn-notice-bar .fn-bd.fn-open{display:block}'
    + '#fn-notice-bar .fn-it + .fn-it{margin-top:12px;padding-top:10px;border-top:1px solid var(--n-line)}'
    + '#fn-notice-bar .fn-ih{color:var(--n-title);font-weight:600;overflow-wrap:anywhere}'
    + '#fn-notice-bar .fn-bd:not(.fn-cut) .fn-dup{display:none}'      /* 按钮上的标题显示得全，正文里就不重复 */
    + '#fn-notice-bar .fn-meta{margin-bottom:4px;font-size:12px}'
    + '#fn-notice-bar .fn-txt{max-width:1000px;white-space:pre-wrap;overflow-wrap:anywhere}'
    + '#fn-notice-bar .fn-txt a{color:var(--n-acc);text-decoration:underline;text-underline-offset:2px}'
    + '@media (max-width:640px){#fn-notice-bar .fn-hd{gap:8px;padding:0 12px}#fn-notice-bar .fn-x,#fn-notice-bar .fn-act span{display:none}'
    + '#fn-notice-bar .fn-new{width:8px;height:8px;padding:0;border:0;border-radius:50%;background:var(--n-acc);font-size:0}#fn-notice-bar .fn-bd{padding:4px 12px 12px}}'
    + '@media (prefers-reduced-motion:reduce){html.fn-anim,#fn-notice-bar .fn-act i{transition:none}}';
  try {                                            /* 不支持的旧浏览器没有动画，其他照常 */
    window.CSS.registerProperty({ name: '--fn-h', syntax: '<length>', inherits: true, initialValue: '0px' });
  } catch(e){}

  function styleOnce(){
    if (document.getElementById(STYLE_ID)) return;
    var s = document.createElement('style');
    s.id = STYLE_ID; s.textContent = CSS;
    (document.head || document.documentElement).appendChild(s);
  }
  function tokenOk(){
    try {
      var t = localStorage.getItem('token');
      if (!t) return false;
      var parts = t.split('.');
      if (parts.length !== 3) return true;      /* 有 token 但非标准 JWT：按已登录处理 */
      var b = parts[1].replace(/-/g, '+').replace(/_/g, '/');
      var pad = b.length % 4;                   /* 缺几个补几个，补错会让 atob 抛错 */
      if (pad) b += new Array((4 - pad) + 1).join('=');
      var p = null;
      try { p = JSON.parse(atob(b)); } catch(e) { p = null; }
      if (p && p.exp && p.exp * 1000 < Date.now()) return false;   /* 明确过期才算未登录 */
      return true;                              /* 解不开也照常显示，避免公告莫名消失 */
    } catch(e){ return false; }
  }
  function get(k){
    var m = document.cookie.match('(?:^|; )' + k + '=([^;]*)');
    try { return m ? decodeURIComponent(m[1]) : localStorage.getItem(k); } catch(e){ return null; }   /* 后者：改用 cookie 之前存的 */
  }
  function set(k, v){
    document.cookie = k + '=' + encodeURIComponent(v || '') + '; path=/; SameSite=Lax' + (location.protocol === 'https:' ? '; Secure' : '') + '; max-age=' + (v ? 31536000 : 0);
    try { localStorage.removeItem(k); } catch(e){}
  }

  function unshift(){
    document.documentElement.classList.remove('fn-notice-on');
    document.documentElement.style.removeProperty('--fn-h');
    var n = document.querySelectorAll('.fn-h-screen');
    for (var i = 0; i < n.length; i++) n[i].classList.remove('fn-h-screen');
  }
  function hide(){
    var e = document.getElementById(ID);
    if (e) e.remove();
    unshift();
  }
  function allowed(){
    var p = location.pathname;
    return p !== '/' && p !== '/index.html' && tokenOk();   /* 登录页、未登录不显示 */
  }
  function live(){                                 /* 页面一直开着时，到点自动撤下 */
    var now = Date.now() + SKEW;
    return CFG.temps.filter(function(t){ return !t.end || now < t.end * 1000; });
  }
  function keys(temps){ return temps.map(function(t){ return t.k; }); }
  function folded(temps){
    var seen;
    try { seen = JSON.parse(get(K_TEMP) || '[]'); } catch(e){ seen = []; }
    return Array.isArray(seen) && keys(temps).every(function(k){ return seen.indexOf(k) >= 0; });
  }

  function day(ts){                                /* 一律按北京时间显示，和后台填的一致 */
    var d = new Date(ts * 1000 + 288e5), hm = ('0' + d.getUTCHours()).slice(-2) + ':' + ('0' + d.getUTCMinutes()).slice(-2);
    return { d: (d.getUTCMonth() + 1) + '-' + d.getUTCDate(), hm: hm };
  }
  function meta(t){
    var s = day(t.start).d + ' 发布';
    if (t.end) { var e = day(t.end); s += ' · ' + e.d + (e.hm === '23:59' ? '' : ' ' + e.hm) + ' 自动下线'; }
    return s;
  }
  function node(tag, cls, text){
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text) e.textContent = text;
    return e;
  }
  function rich(text){                             /* 只把 http(s) 链接变成可点，其余一律纯文本 */
    var box = node('div', 'fn-txt'), re = /https?:\/\/[^\s<>"'\u0080-\uffff]+/g, at = 0, m;
    while ((m = re.exec(text))) {
      var url = m[0].replace(/[.,;:!?)\]}]+$/, '');
      box.appendChild(document.createTextNode(text.slice(at, m.index)));
      var a = node('a', '', url);
      a.href = url; a.target = '_blank'; a.rel = 'noopener noreferrer';
      box.appendChild(a);
      at = re.lastIndex = m.index + url.length;
    }
    box.appendChild(document.createTextNode(text.slice(at)));
    return box;
  }
  function tab(cls, tag, title){                   /* 一个按钮 + 它自己的内容块 */
    var hd = node('button', 'fn-hd ' + cls), act = node('span', 'fn-act'), bd = node('div', 'fn-bd ' + cls), sum = node('span', 'fn-sum', title);
    hd.type = 'button';
    bd.id = 'fn-body-' + cls;
    hd.setAttribute('aria-controls', bd.id);
    act.appendChild(node('span')); act.appendChild(node('i'));
    hd.appendChild(node('span', 'fn-tag', tag)); hd.appendChild(sum); hd.appendChild(act);
    bd.appendChild(node('div', 'fn-ih fn-dup', title));
    return { hd: hd, bd: bd, act: act, sum: sum };
  }

  function build(temps){
    var bar = node('div'), row = node('div', 'fn-row'), tabs = {}, open = '', timer = 0, root = document.documentElement.classList;
    bar.id = ID;
    bar.setAttribute('role', 'region');
    bar.setAttribute('aria-label', '公告');
    bar.setAttribute('data-v', sig(temps));

    function add(k, tag, title, extra){
      var t = tabs[k] = tab('fn-' + k, tag, title);
      if (extra) t.hd.insertBefore(extra, t.act);
      t.hd.onclick = function(){ toggle(k); };
      row.appendChild(t.hd);
      return t.bd;
    }
    function paint(){
      for (var k in tabs) {
        var on = k === open;
        tabs[k].hd.classList.toggle('fn-open', on);
        tabs[k].bd.classList.toggle('fn-open', on);
        tabs[k].hd.setAttribute('aria-expanded', String(on));
        tabs[k].act.firstChild.textContent = on ? '收起' : '展开';
      }
      if (tabs.p && (open === 'p' || get(K_SEEN) === null)) set(K_SEEN, String(CFG.pin.rev));
      if (open === 'p') { var n = tabs.p.hd.querySelector('.fn-new'); if (n) n.remove(); }
    }
    function settle(){ clearTimeout(timer); root.remove('fn-anim'); paint(); }
    function toggle(k){                            /* 各管各的，一次只展开一个 */
      settle();
      var was = tabs[open];
      open = open === k ? '' : k;
      if (temps.length) set(K_TEMP, open === 't' ? null : JSON.stringify(keys(temps)));
      set(K_PIN, open === 'p' ? '1' : null);
      paint();
      root.add('fn-anim');
      shift(bar);
      if (!open) was.bd.classList.add('fn-open');  /* 收起时内容留到动画结束，不会先变成空白 */
      timer = setTimeout(settle, 220);
    }

    if (temps.length) {
      var bt = add('t', '临时', temps[0].title, node('span', 'fn-x', day(temps[0].start).d + (temps.length > 1 ? ' · 共 ' + temps.length + ' 条' : '')));
      temps.forEach(function(t, i){
        var it = node('div', 'fn-it');
        if (i) it.appendChild(node('div', 'fn-ih', t.title));
        it.appendChild(node('div', 'fn-meta', meta(t)));
        if (t.text) it.appendChild(rich(t.text));
        bt.appendChild(it);
      });
    }
    if (CFG.pin) {
      var seen = get(K_SEEN);
      add('p', '常驻', CFG.pin.title, seen !== null && seen !== String(CFG.pin.rev) ? node('span', 'fn-new', '有更新') : null).appendChild(rich(CFG.pin.text));
    }
    open = temps.length && !folded(temps) ? 't' : CFG.pin && get(K_PIN) === '1' ? 'p' : '';
    paint();
    bar.appendChild(row);
    for (var k in tabs) bar.appendChild(tabs[k].bd);
    document.body.appendChild(bar);
    return bar;
  }
  function sig(temps){ return keys(temps).concat(CFG.pin ? 'p' + CFG.pin.rev : '').join('|'); }
  function shift(bar){
    var root = document.getElementById('root');
    var el = root && root.firstElementChild;
    if (!el) return;
    var cs = window.getComputedStyle(el);
    var hh = parseFloat(cs.height) || 0;
    var mh = parseFloat(cs.minHeight) || 0;
    if (hh >= window.innerHeight - 2 || mh >= window.innerHeight - 2) {
      el.classList.add('fn-h-screen');
    }
    var hd = bar.querySelectorAll('.fn-hd'), bd = bar.querySelectorAll('.fn-bd');
    for (var i = 0; i < hd.length; i++) {          /* 标题在按钮上被截断时，正文开头补一遍完整的 */
      var t = hd[i].querySelector('.fn-sum');
      bd[i].classList.toggle('fn-cut', t.scrollWidth > t.clientWidth);
    }
    bar.style.height = 'auto';                     /* 量出内容需要的高度，再交给 --fn-h 去动 */
    var h = Math.round(bar.getBoundingClientRect().height);
    bar.style.height = '';
    if (h > 0) document.documentElement.style.setProperty('--fn-h', h + 'px');
    document.documentElement.classList.add('fn-notice-on');
  }
  function load(){                                 /* 登录后取一次，之后每 5 分钟取一次 */
    var token = localStorage.getItem('token');
    if (!allowed() || (token === LOADED && Date.now() - LOADED_AT < 300000)) return;
    if (token !== LOADED) CFG = { temps: [], pin: null };
    LOADED = token; LOADED_AT = Date.now();
    fetch('/api/v1/notice', { method: 'POST', headers: { Authorization: token } }).then(function(r){ return r.json(); }).then(function(r){
      if (r.code !== 0 || !r.data || token !== localStorage.getItem('token')) return;
      SKEW = r.data.now * 1000 - Date.now();
      r.data.temps.forEach(function(t){ t.k = t.id + ':' + t.rev; });
      CFG = r.data;
      render();
    }).catch(function(){});                        /* 取不到就不显示，下次再试 */
  }
  function render(){
    if (!document.body) return;
    load();
    var temps = live();
    if ((!temps.length && !CFG.pin) || !allowed()) { hide(); return; }
    styleOnce();
    var bar = document.getElementById(ID);
    if (bar && bar.getAttribute('data-v') === sig(temps)) { if (!document.documentElement.classList.contains('fn-anim')) shift(bar); return; }
    if (bar) bar.remove();
    unshift();
    shift(build(temps));
  }
  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', render);
  } else { render(); }
  setInterval(render, 1000);                       /* SPA 路由/登录态变化、公告到点下线 */
  window.addEventListener('popstate', render);
  window.addEventListener('storage', render);
})();
