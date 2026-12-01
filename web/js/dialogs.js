/* 弹窗与提示浮层：原生 <dialog> 顶层控制、动画降级适配与 Popover 提示初始化。 */
let supportsDisplayTransition;

/** 检测当前浏览器是否支持 display 离散过渡动画 */
function canTransitionDisplay() {
  if (supportsDisplayTransition !== undefined) return supportsDisplayTransition;
  if (typeof CSS === 'undefined' || !CSS.supports?.('transition-behavior', 'allow-discrete') || typeof document === 'undefined' || !document.body) {
    return false;
  }
  const probe = document.createElement('div');
  probe.style.cssText = 'transition: display 1s allow-discrete !important; display: block;';
  document.body.appendChild(probe);
  getComputedStyle(probe).display;
  probe.style.display = 'none';
  supportsDisplayTransition = getComputedStyle(probe).display === 'block';
  probe.remove();
  return supportsDisplayTransition;
}

/** 检测当前环境是否原生支持 overlay 与离散显示顶层退场过渡 */
function supportsTopLayerExit() {
  return Boolean(typeof CSS !== 'undefined' && CSS.supports?.('overlay', 'auto') && canTransitionDisplay());
}

/** 对不支持原生顶层退场过渡的弹窗执行 data-closing 动画后关闭 */
async function animateCloseDialog(modal) {
  if (!modal || !modal.open) return;
  modal.setAttribute('data-closing', '');
  const animations = typeof modal.getAnimations === 'function' ? modal.getAnimations({subtree: true}) : [];
  if (animations.length > 0) {
    await Promise.race([
      Promise.allSettled(animations.map(animation => animation.finished)),
      new Promise(resolve => setTimeout(resolve, 2000)),
    ]);
  }
  if (!modal.hasAttribute('data-closing')) return;
  modal.removeAttribute('data-closing');
  if (modal.open) modal.close();
}

/** 以原生模态弹窗方式打开指定 ID 的 dialog */
function openModal(id) {
  const modal = $(id);
  if (!modal) return;
  modal.removeAttribute?.('data-closing');
  if (!modal.open) modal.showModal();
}

/** 关闭指定 ID 的模态弹窗，并在需要时执行兼容退场过渡 */
async function closeModal(id) {
  const modal = $(id);
  if (!modal || !modal.open) return;
  if (supportsTopLayerExit()) {
    modal.close();
    return;
  }
  await animateCloseDialog(modal);
}

/** 判断指针事件坐标是否落在弹窗内容区域外侧，用于 closedby 兜底 */
function isOutsideDialogBounds(event, modal) {
  const rect = modal.getBoundingClientRect();
  return event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom;
}

/** 初始化所有原生 dialog 的防误关控制、退出动画拦截与 closedby 兼容兜底 */
function initDialogs() {
  if (typeof document === 'undefined' || typeof document.querySelectorAll !== 'function') return;
  for (const modal of document.querySelectorAll('dialog.modal')) {
    if (modal.classList.contains('solid')) {
      modal.addEventListener?.('cancel', event => event.preventDefault());
      continue;
    }
    if (!supportsTopLayerExit()) {
      modal.addEventListener?.('cancel', event => {
        event.preventDefault();
        closeModal(modal.id);
      });
    }
  }
  if (typeof HTMLDialogElement !== 'undefined' && !('closedBy' in HTMLDialogElement.prototype)) {
    for (const modal of document.querySelectorAll('dialog.modal[closedby="any"]')) {
      let pressedOutside = false;
      modal.addEventListener?.('pointerdown', event => { pressedOutside = isOutsideDialogBounds(event, modal); });
      modal.addEventListener?.('pointerup', event => {
        if (pressedOutside && isOutsideDialogBounds(event, modal)) closeModal(modal.id);
        pressedOutside = false;
      });
    }
  }
}

/** 预先为 [interestfor] 触发器绑定无障碍语义（role="tooltip" 与 aria-describedby），并设置提示兜底 */
function initTooltips() {
  if (typeof document === 'undefined' || typeof document.querySelectorAll !== 'function') return;
  const triggers = document.querySelectorAll('[interestfor]');
  if (!triggers || !triggers.length) return;

  const hasNativeInterest = typeof HTMLButtonElement !== 'undefined' && 'interestForElement' in HTMLButtonElement.prototype;
  const hasNativePopover = typeof HTMLElement !== 'undefined' && Object.hasOwn(HTMLElement.prototype, 'popover');
  const hasAnchorPos = typeof CSS !== 'undefined' && CSS.supports?.('position-area', 'block-start');
  let activeTip = null;
  let showTimer = null;
  let hideTimer = null;

  const closeActiveTip = () => {
    clearTimeout(showTimer);
    clearTimeout(hideTimer);
    if (activeTip && activeTip.matches?.(':popover-open')) activeTip.hidePopover?.();
    activeTip = null;
  };

  if (!hasNativeInterest && hasNativePopover) {
    document.addEventListener?.('keydown', event => {
      if (event.key === 'Escape' && activeTip) closeActiveTip();
    });
  }

  const positionFallbackTip = (trigger, tip) => {
    const triggerRect = trigger.getBoundingClientRect();
    tip.style.position = 'fixed';
    tip.style.inset = 'auto';
    tip.style.margin = '0';
    const tipRect = tip.getBoundingClientRect();
    const viewW = window.innerWidth || document.documentElement.clientWidth || 1024;
    const viewH = window.innerHeight || document.documentElement.clientHeight || 768;
    const left = Math.max(8, Math.min(triggerRect.left + (triggerRect.width - tipRect.width) / 2, viewW - tipRect.width - 8));
    let top = triggerRect.top - tipRect.height - 8;
    if (top < 8) top = Math.min(triggerRect.bottom + 8, viewH - tipRect.height - 8);
    tip.style.left = Math.round(left) + 'px';
    tip.style.top = Math.round(Math.max(8, top)) + 'px';
  };

  for (const trigger of triggers) {
    const tipId = trigger.getAttribute('interestfor');
    if (!tipId) continue;
    const tip = $(tipId);
    if (!tip) continue;

    if (!tip.getAttribute('role')) tip.setAttribute('role', 'tooltip');
    const hintText = String(tip.textContent || '').replace(/\s+/g, ' ').trim();
    const triggerLabel = String(trigger.getAttribute('aria-label') || trigger.textContent || '').replace(/\s+/g, ' ').trim();
    if (hintText && hintText !== triggerLabel && !trigger.hasAttribute('aria-describedby') && !trigger.hasAttribute('aria-labelledby')) {
      trigger.setAttribute('aria-describedby', tipId);
    }

    if (hasNativeInterest) continue;
    if (!hasNativePopover || typeof tip.showPopover !== 'function') {
      if (hintText && !trigger.getAttribute('title')) trigger.setAttribute('title', hintText);
      continue;
    }

    const anchorToken = `--tip-src-${tipId}`;
    const openTip = () => {
      clearTimeout(hideTimer);
      if (activeTip && activeTip !== tip && activeTip.matches?.(':popover-open')) {
        activeTip.hidePopover?.();
      }
      if (hasAnchorPos) {
        trigger.style.anchorName = anchorToken;
        tip.style.positionAnchor = anchorToken;
      }
      if (!tip.matches?.(':popover-open')) tip.showPopover();
      activeTip = tip;
      if (!hasAnchorPos && typeof tip.getBoundingClientRect === 'function') positionFallbackTip(trigger, tip);
    };
    const scheduleShow = delay => {
      clearTimeout(hideTimer);
      clearTimeout(showTimer);
      showTimer = setTimeout(openTip, activeTip ? 0 : delay);
    };
    const scheduleHide = () => {
      clearTimeout(showTimer);
      clearTimeout(hideTimer);
      hideTimer = setTimeout(() => {
        if (tip.matches?.(':popover-open')) tip.hidePopover();
        if (activeTip === tip) activeTip = null;
      }, 120);
    };

    trigger.addEventListener?.('pointerenter', () => scheduleShow(180));
    trigger.addEventListener?.('pointerleave', scheduleHide);
    trigger.addEventListener?.('focusin', () => scheduleShow(0));
    trigger.addEventListener?.('focusout', scheduleHide);
    trigger.addEventListener?.('keydown', event => {
      if (event.key === 'Escape' && tip.matches?.(':popover-open')) {
        clearTimeout(showTimer);
        tip.hidePopover();
        if (activeTip === tip) activeTip = null;
      }
    });
    tip.addEventListener?.('pointerenter', () => clearTimeout(hideTimer));
    tip.addEventListener?.('pointerleave', scheduleHide);
  }
}

initDialogs();
initTooltips();

/* ---- 扫描提示（扫描问题 + 数据行的日期/房间提示） ---- */
function openProblems() {
  const W = S.D.filter(hasWarn), dw = W.filter(r => r.date_warn).length, ln = x => `<div>${esc(x)}</div>`;
  $('pbody').innerHTML = (S.PR.length ? `<div class="muted">扫描问题 ${S.PR.length} 个</div>` + S.PR.map(ln).join('') : '')
    + (W.length ? `<div class="muted" style="margin-top:8px">数据行提示 ${W.length} 个（其中 session 日期 ≠ 目录日期 ${dw} 个，设备文件夹 ≠ 设备SN 后 4 位 ${W.filter(r => r.dev_diff).length} 个）。上传路径里的日期取自 session 目录名；日期/房间被覆盖的行已标黄，房间格式不规范的「房间」格、与 SN 不符的「设备」格已标橙</div>`
      + W.slice(0, 200).map(r => ln(r.name + '：' + [r.date_warn, r.room_bad, r.room_diff, r.dev_diff].filter(Boolean).join('；'))).join('') + (W.length > 200 ? ln(`…仅列出前 200 条，其余请在数据列表用状态「有提示」筛选查看`) : '') : '');
  openModal('mp');
}

/* ---- 目录选择（浏览服务端文件系统；Windows 空路径列盘符，可多选） ---- */
async function openBrowse() { openModal('mb'); await browse(''); }
let browseController = null;
let browseRequestId = 0;

async function browse(path) {
  browseController?.abort();
  const controller = new AbortController();
  const requestId = ++browseRequestId;
  browseController = controller;

  try {
    const query = new URLSearchParams({path: path || ''});
    const result = await requestJSON('/api/browse?' + query, {signal: controller.signal});
    if (requestId !== browseRequestId) return;
    S.bcur = result.path;
    $('bp').textContent = result.path || '（我的电脑：可勾选多个盘符）';
    $('bh').textContent = result.hint?.length ? '✓ 此目录包含：' + result.hint.join(', ') : '';
    $('bl').innerHTML = (result.parent !== null ? `<div><input type="checkbox" style="visibility:hidden"><span data-act="enter" data-p="${esc(result.parent)}">⬆ 上一级</span></div>` : '')
      + (result.dirs || []).map(dir => `<div><input type="checkbox" data-f="${esc(dir.full)}"><span data-act="enter" data-p="${esc(dir.full)}" title="${esc(dir.full)}">📁 ${esc(dir.name)}</span></div>`).join('');
    $('bl').scrollTop = 0;
  } catch (error) {
    if (error.name !== 'AbortError' && requestId === browseRequestId) toast(error.message || '读取目录失败');
  } finally {
    if (requestId === browseRequestId) browseController = null;
  }
}
async function addRoots() {
  const a = [...$('bl').querySelectorAll('input:checked')].map(e => e.dataset.f);
  if (!a.length && S.bcur) a.push(S.bcur);
  if (!a.length) return toast('请勾选或进入一个目录');
  await api('/api/roots', {add: a}); closeModal('mb'); poll();
}
async function removeRoot(p) {
  if (S.scanning) return toast('正在扫描，暂不能修改目录');
  await api('/api/roots', {remove: [p]}); poll();
}

/* ---- OSS 配置 ---- */
const CFG_FIELDS = ['storage_type', 'endpoint', 'bucket', 'bucket_umi', 'ak', 'sk', 'net_wait'];
let configLoadController = null;

/** 重新加载存储连接、重连配置及配置方案列表 */
async function reloadConfigForm() {
  configLoadController?.abort();
  const controller = new AbortController();
  configLoadController = controller;
  try {
    const [config, profiles] = await Promise.all([
      requestJSON('/api/config', {signal: controller.signal}),
      requestJSON('/api/config/profiles', {signal: controller.signal})
    ]);
    if (configLoadController !== controller) return null;

    for (const key of CFG_FIELDS) {
      if (key !== 'sk') $('c_' + key).value = config[key] || '';
    }
    $('c_sk').value = '';
    $('c_sk').placeholder = config.has_sk ? '已保存（留空不修改）' : '请输入';
    $('c_profile_select').innerHTML = (profiles.profiles || []).map(profile =>
      `<option value="${esc(profile.id)}">${esc(profile.name)}${profile.active ? '（当前生效）' : ''}</option>`
    ).join('');
    $('c_profile_select').value = profiles.active_profile_id || '';
    $('cmsg').textContent = '';
    $('cmsg').style.color = '';
    return config;
  } catch (error) {
    if (error.name !== 'AbortError' && configLoadController === controller) toast(error.message || '读取配置失败');
    return null;
  } finally {
    if (configLoadController === controller) configLoadController = null;
  }
}
function closeConfigRequests() {
  configLoadController?.abort();
  browseController?.abort();
}
async function openConfig() {
  const config = await reloadConfigForm();
  if (!config) return;
  openModal('mc');
}
function configFormValues() {
  const b = {}; for (const k of CFG_FIELDS) b[k] = $('c_' + k).value;
  return b;
}
async function saveConfig(test) {
  const sv = await api('/api/config', configFormValues());
  if (!sv.ok) { $('cmsg').textContent = '未保存：' + (sv.error || '失败'); $('cmsg').style.color = 'var(--bad)'; return; }
  $('cmsg').textContent = '当前配置已保存'; $('cmsg').style.color = '';
  await reloadConfigForm();
  if (test) { $('cmsg').textContent = '测试当前配置…'; const r = await api('/api/config/test', {}); $('cmsg').textContent = r.msg; $('cmsg').style.color = r.ok ? 'var(--ok)' : 'var(--bad)'; }
  poll();
}
async function switchConfigProfile() {
  const id = $('c_profile_select').value;
  if (!id) return toast('没有可切换的配置');
  const r = await api('/api/config/profiles', {action: 'activate', id});
  if (!r.ok) return;
  await reloadConfigForm(); poll();
  toast('已切换配置');
}
async function saveConfigAsProfile() {
  const name = $('c_profile_name').value.trim();
  if (!name) return toast('请输入新配置名称');
  const r = await api('/api/config/profiles', {action: 'create', name, config: configFormValues()});
  if (!r.ok) return;
  $('c_profile_name').value = '';
  await reloadConfigForm(); poll();
  toast('已另存为并切换到新配置');
}
async function deleteConfigProfile() {
  const id = $('c_profile_select').value;
  const name = $('c_profile_select').selectedOptions[0]?.textContent || '所选配置';
  if (!id || !confirm(`确定删除配置“${name}”吗？不会删除 OSS 云端数据。`)) return;
  const r = await api('/api/config/profiles', {action: 'delete', id});
  if (!r.ok) return;
  await reloadConfigForm(); poll();
  toast('配置已删除');
}

/* ---- 退出服务（等同于关闭 cmd 窗口） ---- */
async function shutdown() {
  if (!confirm('退出服务？（等同于关闭 cmd 窗口）')) return;
  const post = body => fetch('/api/shutdown', {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(body)});
  try {
    let response = await post({});
    if (response.status === 409) {
      const result = await response.json().catch(() => ({}));
      if (!confirm((result.error || '仍有任务在运行') + '\n\n仍要退出吗？')) return;
      response = await post({force: true});
    }
    if (!response.ok) {
      const result = await response.json().catch(() => ({}));
      throw new Error(result.error || `退出失败：HTTP ${response.status}`);
    }
    stopLiveUpdates();
    closeConfigRequests();
    openModal('bye');
  } catch (error) {
    toast(error.message || '退出服务请求失败');
  }
}


/* ---- 累计采集时长明细：按设备 / 按人员（对当前查询结果）。数据列表在前端汇总，上传记录用后端按数据集去重的汇总 ---- */
function groupBy(rows, keyFn, snFn) {
  const m = new Map();
  for (const r of rows) { const k = keyFn(r) || '（空）', g = m.get(k) || {k, sn: snFn ? snFn(r) : '', n: 0, duration: 0, size: 0}; g.n++; g.duration += r.duration || 0; g.size += r.size || 0; m.set(k, g); }
  return [...m.values()].sort((a, b) => b.duration - a.duration);
}
function groupTable(title, items, withSn) {
  const tot = items.reduce((a, g) => [a[0] + g.n, a[1] + g.duration, a[2] + g.size], [0, 0, 0]);
  return `<h4>${title}</h4><table><thead><tr><th>${title.replace('按', '')}</th>${withSn ? '<th>设备SN</th>' : ''}<th class="n">数据集数</th><th class="n">累计采集时长</th><th class="n">占比</th><th class="n">体积</th></tr></thead><tbody>`
    + items.map(g => `<tr><td>${esc(g.k || '（空）')}</td>${withSn ? `<td>${esc(g.sn)}</td>` : ''}<td class="n">${g.n}</td><td class="n">${hms(g.duration)}</td><td class="n">${tot[1] ? (100 * g.duration / tot[1]).toFixed(1) : 0}%</td><td class="n">${sz(g.size)}</td></tr>`).join('')
    + `</tbody><tfoot><tr><td${withSn ? ' colspan="2"' : ''}>合计</td><td class="n">${tot[0]}</td><td class="n">${hms(tot[1])}</td><td class="n">100%</td><td class="n">${sz(tot[2])}</td></tr></tfoot></table>`;
}
function openGroups() {
  let dev, op, scope;
  if (S.view === 2) { dev = S.RS.by_device || []; op = S.RS.by_operator || []; scope = '上传记录的当前查询结果（同一数据集多次上传只算一次）'; }
  else { dev = groupBy(S.R, r => r.device, r => r.device_sn); op = groupBy(S.R, r => r.operator); scope = '数据列表的当前查询结果'; }
  $('gscope').textContent = '范围：' + scope;
  $('gbody').innerHTML = groupTable('按设备', dev, true) + groupTable('按人员', op, false);
  openModal('mg');
}
async function openFolder(el) {
  const r = await api('/api/open', {id: el.dataset.id, rel: el.dataset.rel, target: el.dataset.target || ''});
  if (r.ok) toast('已打开：' + r.path);
}


/* ---- 移动会话：umi_normal ⇄ umi_calibration（同层级路径，只改名移动）。先预览、勾选，再确认 ----
   ISuit-V3：自动判定为标定的错放数据（openMove 无参数）；UMI_v3：用户看过视频后手动选择方向（data-to=calibration|normal，对勾选的会话） */
async function openMove(el) {
  if (S.busy || S.scanning) return toast('扫描/任务进行中，暂时不能移动');
  const to = (el && el.dataset && el.dataset.to) || '';
  if (to) return openMoveManual(S.D.filter(r => S.sel.has(r.id) && isUmi(r) && r.type !== to).map(r => r.id), to);
  const j = await api('/api/move/plan'); if (!j.plans) return;
  S.MV = j.plans; S.moveTo = ''; renderMove(); openModal('mm');
}
async function openMoveManual(ids, to) {
  if (S.busy || S.scanning) return toast('扫描/任务进行中，暂时不能移动');
  if (!ids.length) return toast(to === 'calibration' ? '请先勾选要移到标定的 UMI_v3 常规会话（点会话名可预览视频）' : '请先勾选要移回常规的 UMI_v3 标定会话');
  const j = await api('/api/move/preview', {ids, to}); if (!j.plans) return;
  S.MV = j.plans; S.moveTo = to; renderMove(); openModal('mm');
}
const DIRS = {normal: 'umi_normal', calibration: 'umi_calibration', MK_UMI: 'MK_UMI', MK_MK: 'MK_MK'};
function renderMove(res) {
  const byId = new Map(S.D.map(r => [r.id, r])), P = S.MV || [], man = !!S.moveTo, to = S.moveTo || 'calibration';
  $('mmTitle').textContent = !man ? '整理错放数据（ISuit-V3）' : to === 'calibration' ? '移到标定（手动选择）' : '移回常规（手动选择）';
  $('mmDesc').textContent = !man ? 'umi_normal 下被判定需要整理的会话与设备目录（标定 → umi_calibration；任务名含 UMI → MK_UMI；以 _MK 结尾的设备目录 → MK_MK）。只做改名移动，不复制、不覆盖。'
    : `把勾选的会话从 ${DIRS[to === 'calibration' ? 'normal' : 'calibration']} 移到 ${DIRS[to]} 的同层级目录。只做改名移动，不复制、不覆盖。`;
  $('mbody').innerHTML = P.length ? `<table><thead><tr><th><input type="checkbox" id="mvall" checked></th><th>会话 / 设备目录</th><th>任务名</th><th>${man ? '时长' : '判定依据'}</th><th>目标目录</th><th>目标路径</th><th>提示</th></tr></thead><tbody>`
    + P.map(p => { const isDir = p.kind === 'device_dir', r = isDir ? {} : (byId.get(p.id) || {}), up = !isDir && r.up_state === '已上传', targetDir = DIRS[p.to] || p.to;
      return `<tr><td><input type="checkbox" data-mv="${esc(p.id)}" ${p.blocked ? 'disabled' : 'checked'}></td><td title="${esc(p.source)}">${esc(p.name)}${isDir ? ' ' + tag('设备目录', 'wn', '将移动整个设备目录及其下所有子目录') : ''}</td><td>${esc(r.task)}</td><td>${man ? hms(r.duration) : esc(p.reason)}</td><td>${tag(targetDir, p.to === 'calibration' ? 'wn' : '')}</td><td class="muted" title="${esc(p.target)}">${esc(p.target)}</td>`
        + `<td>${p.blocked ? tag('不能移动', 'bad', p.blocked) : up ? tag('已上传', 'wn', `已按 umi_normal 路径上传过；移动后 OSS 路径将按 ${targetDir} 规则变化，需要重新上传，OSS 上旧路径的数据需自行处理`) : ''}</td></tr>`; }).join('') + '</tbody></table>'
    : `<div class="empty">${man ? '没有可移动的会话' : '没有需要移动的数据（umi_normal 下没有需要整理的会话或 *_MK 设备目录）'}</div>`;
  $('mres').innerHTML = res ? `<div class="ok-text">已移动 ${res.moved.length} 个</div>` + res.failed.map(f => `<div class="e-text">✘ ${esc(f.name || f.id)}：${esc(f.error)}</div>`).join('') : '';
  $('mgo').disabled = !P.some(p => !p.blocked);
}
async function doMove() {
  const checked = [...$('mbody').querySelectorAll('input[data-mv]:checked')], ids = checked.map(e => e.dataset.mv);
  if (!ids.length) return toast('请勾选要移动的数据');
  let confirmMsg;
  if (S.moveTo) {
    const to = S.moveTo, from = to === 'calibration' ? 'normal' : 'calibration';
    confirmMsg = `把 ${ids.length} 个会话从 ${DIRS[from]} 移动到 ${DIRS[to]}？\n\n只移动文件夹（同盘改名，不复制、不覆盖），原位置不会留下数据；留下的空目录不会删除。`;
  } else {
    const idSet = new Set(ids), targets = [...new Set((S.MV || []).filter(p => idSet.has(p.id)).map(p => DIRS[p.to] || p.to))];
    confirmMsg = `把 ${ids.length} 项从 umi_normal 移动到 ${targets.join(' / ')}？\n\n只移动文件夹（同盘改名，不复制、不覆盖），原位置不会留下数据；留下的空目录不会删除。`;
  }
  if (!confirm(confirmMsg)) return;
  $('mgo').disabled = true;
  const r = await api('/api/move', S.moveTo ? {ids, to: S.moveTo} : {ids});
  if (!r.moved) { $('mgo').disabled = false; return; }
  r.moved.forEach(m => setRowSelected(m.id, false));
  S.MV = S.MV.filter(p => !r.moved.some(m => m.id === p.id));
  toast(`已移动 ${r.moved.length} 个` + (r.failed.length ? `，${r.failed.length} 个失败` : '') + (r.moved.some(m => m.rescan) ? '（部分需重新扫描）' : ''));
  await poll(); renderMove(r);
}

/* ---- 完整运行日志查看弹窗（按需拉取全量内存日志，关闭即释放视图内存） ---- */
let fullLogRequestId = 0;

/** 创建单行日志 DOM 元素 */
function createFullLogRow(line) {
  const item = document.createElement('div');
  const clsName = classifyLogLine(line);
  if (clsName) item.className = clsName;
  item.textContent = line;
  return item;
}

/** 更新完整日志弹窗顶部来源计数与筛选状态提示 */
function updateFullLogHeader(filteredCount) {
  const v = S.logViewer;
  $('mlTabJob')?.classList.toggle('on', v.source === 'job');
  $('mlTabScan')?.classList.toggle('on', v.source === 'scan');
  if ($('mlTabJob')) $('mlTabJob').textContent = `任务日志 (${v.jobCount || 0})`;
  if ($('mlTabScan')) $('mlTabScan').textContent = `扫描日志 (${v.scanCount || 0})`;
  const total = v.lines.length;
  const srcLabel = v.source === 'scan' ? '扫描' : '任务';
  if ($('mlMeta')) {
    $('mlMeta').textContent = filteredCount === total
      ? `${srcLabel} · 共 ${total} 行（上限 ${v.limit}）`
      : `${srcLabel} · 命中 ${filteredCount} / ${total} 行（上限 ${v.limit}）`;
  }
  if ($('mlFollowBtn')) $('mlFollowBtn').hidden = v.follow;
}

/** 渲染完整日志弹窗正文，并按当前跟随状态决定是否自动吸底 */
function renderFullLog(scrollToBottom) {
  const v = S.logViewer, body = $('mlBody');
  if (!v.open || !body) return;
  const visible = filterLogLines(v.lines, v.level, v.query);
  updateFullLogHeader(visible.length);
  if (!visible.length) {
    body.innerHTML = `<div class="ml-empty">${v.lines.length ? '没有匹配筛选条件的日志' : '暂无日志记录'}</div>`;
    return;
  }
  const fragment = document.createDocumentFragment();
  for (const line of visible) fragment.append(createFullLogRow(line));
  body.replaceChildren(fragment);
  if (scrollToBottom || v.follow) body.scrollTop = body.scrollHeight;
}

/** 向当前打开的完整日志弹窗增量追加 SSE 推送的新行，避免全量重建 DOM */
function appendFullLogDelta(source, id, delta, reset) {
  const v = S.logViewer;
  if (!v.open || !Array.isArray(delta)) return;
  if (source === 'job') {
    v.jobCount = reset ? delta.length : Math.min(v.limit, (v.jobCount || 0) + delta.length);
    v.jobID = id || '';
  } else if (source === 'scan') {
    v.scanCount = reset ? delta.length : Math.min(v.limit, (v.scanCount || 0) + delta.length);
    v.scanID = Number(id || 0);
  }
  if (source !== v.source) {
    updateFullLogHeader(filterLogLines(v.lines, v.level, v.query).length);
    return;
  }
  if (reset) {
    v.lines = delta.slice(-v.limit);
    renderFullLog(v.follow);
    return;
  }
  if (!delta.length) return;
  v.lines = v.lines.concat(delta).slice(-v.limit);
  const body = $('mlBody');
  if (!body) return;
  const matched = filterLogLines(delta, v.level, v.query);
  const totalVisible = filterLogLines(v.lines, v.level, v.query).length;
  updateFullLogHeader(totalVisible);
  if (!matched.length) return;
  if (body.firstElementChild?.classList.contains('ml-empty')) body.replaceChildren();
  const fragment = document.createDocumentFragment();
  for (const line of matched) fragment.append(createFullLogRow(line));
  body.append(fragment);
  const overflow = body.children.length - totalVisible;
  for (let i = 0; i < overflow && body.firstElementChild; i++) body.firstElementChild.remove();
  if (v.follow) body.scrollTop = body.scrollHeight;
}

/** 按需从服务端拉取内存中保留的完整日志（不落盘） */
async function loadFullLog(source) {
  const requestId = ++fullLogRequestId;
  const qs = source ? '?source=' + encodeURIComponent(source) : '';
  const data = await api('/api/logs' + qs);
  if (requestId !== fullLogRequestId || !S.logViewer.open || !data || !Array.isArray(data.lines)) return;
  const v = S.logViewer;
  v.source = data.source || source || 'job';
  v.jobID = data.job_id || '';
  v.scanID = Number(data.scan_id || 0);
  v.jobCount = Number(data.job_count || 0);
  v.scanCount = Number(data.scan_count || 0);
  v.limit = Number(data.limit || 5000);
  v.lines = data.lines;
  renderFullLog(v.follow);
}

/** 打开完整运行日志查看弹窗并拉取最新完整历史 */
async function openFullLog() {
  const v = S.logViewer;
  v.open = true;
  v.follow = true;
  v.level = $('mlLevel')?.value || 'all';
  v.query = $('mlQuery')?.value || '';
  openModal('ml');
  await loadFullLog('');
}

/** 切换完整日志弹窗内的来源标签（任务日志 / 扫描日志） */
function switchFullLogTab(source) {
  if (!source || S.logViewer.source === source) return;
  S.logViewer.source = source;
  S.logViewer.follow = true;
  loadFullLog(source);
}

/** 恢复自动吸底并滚动到完整日志末尾 */
function scrollFullLogToBottom() {
  const body = $('mlBody');
  S.logViewer.follow = true;
  if (body) body.scrollTop = body.scrollHeight;
  if ($('mlFollowBtn')) $('mlFollowBtn').hidden = true;
}

/** 复制当前筛选后的完整日志文本到剪贴板 */
async function copyFullLog() {
  const v = S.logViewer;
  const text = filterLogLines(v.lines, v.level, v.query).join('\n');
  if (!text) return toast('没有可复制的日志');
  try {
    await navigator.clipboard.writeText(text);
    toast('已复制当前视图日志');
  } catch (_) {
    toast('复制失败，请手动选中复制');
  }
}

/** 仅在浏览器内存中打包下载 .txt 临时排错副本，不在服务端生成本地日志 */
function exportFullLog() {
  const v = S.logViewer;
  const text = filterLogLines(v.lines, v.level, v.query).join('\n');
  if (!text) return toast('没有可导出的日志');
  const blob = new Blob([text + '\n'], {type: 'text/plain;charset=utf-8'});
  const url = URL.createObjectURL(blob);
  const link = document.createElement('a');
  const stamp = new Date().toISOString().slice(0, 19).replace(/[:T]/g, '-');
  link.href = url;
  link.download = `umi-${v.source}-${stamp}.txt`;
  link.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

/** 关闭完整日志弹窗后释放内存中的大数组与 DOM 节点 */
function releaseFullLog() {
  fullLogRequestId++;
  S.logViewer.open = false;
  S.logViewer.lines = [];
  $('mlBody')?.replaceChildren();
}
