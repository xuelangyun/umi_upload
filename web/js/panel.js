/* 页面上方的各个面板：应用栏控件、中断提示、数据源卡片、进度卡片、日志。只负责「把状态画出来」。 */
const CFG_KEY = {order: 'order', ds_jobs: 'ds_jobs'};   // 配置项 → /api/state 里的字段

function renderControls(s) {
  document.querySelectorAll('[data-act=cfg]').forEach(b => b.classList.toggle('on', String(s[CFG_KEY[b.dataset.k]]) === b.dataset.v));
  document.querySelectorAll('[data-show]').forEach(e => e.hidden = e.dataset.show !== s.method);      // 方式相关的控件
}

/* 数据源卡片上的「格式 → 桶」：目录名决定会话格式，格式决定上传到哪个桶（两种格式可同时使用） */
function renderBuckets(s) {
  S.buckets = s.buckets || {}; S.formats = s.formats || {};
  const el = $('bkInfo');
  const html = Object.keys(S.buckets).map(f => `<span class="tag f-${f === 'umi_v3' ? 'umi' : 'isuit'}" title="${esc(S.formats[f])} 格式的数据上传到这个桶；在「配置」里修改">${esc(S.formats[f] || f)} → ${esc(S.buckets[f])}</span>`).join('');
  if (el.innerHTML !== html) el.innerHTML = html;
}

function renderNotice(n) {
  const e = $('notice');
  if (!n) { if (!e.hidden) e.hidden = true; return; }
  if (e.hidden) e.hidden = false;
  const html = `<span>⚠ 上次${{upload: '上传', verify: '快速校验', verify_deep: '深度校验'}[n.action] || '任务'}被中断（${esc(n.started_at)}，已完成 ${n.ok}/${n.total}）。已传完的数据不受影响，重新「上传选中」会跳过已完成的、未完成的从断点继续。</span><span class="grow"></span><button class="btn small" data-act="ackNotice">知道了</button>`;
  if (e.innerHTML !== html) e.innerHTML = html;
}

function renderRoots(roots) {
  const el = $('roots');
  const html = roots.map(r => `<span class="chip" title="${esc(r)}">${esc(r)}<i data-act="rmRoot" data-r="${esc(r)}">✕</i></span>`).join('');
  if (el.innerHTML !== html) el.innerHTML = html;
}

/* 城市+房间 → 上传路径里的 PRT 目录预览 */
function prt() {
  const c = ($('city').value || '').toUpperCase().replace(/[^A-Z]/g, ''), r = ($('room').value || '').replace(/\D/g, '');
  const e = $('prtp'); e.classList.toggle('ov', !!(c && r));
  e.textContent = c && r ? '覆盖本地 → PRT_' + c + '_room' + r : '按本地目录名';
}

/* 扫描中的按钮/提示状态（防重复点击） */
function setScanUi(sc, nRoots) {
  const running = !!sc.running;
  S.scanning = running;
  const button = $('scanBtn');
  if (button.dataset.scanning !== String(running)) {
    button.dataset.scanning = String(running);
    button.innerHTML = running ? '<span class="spin"></span> 扫描中…' : '扫描';
  }
  const scanDisabled = running || S.busy;
  if (button.disabled !== scanDisabled) button.disabled = scanDisabled;
  const addButton = $('addBtn');
  if (addButton.disabled !== running) addButton.disabled = running;
  const wrapper = $('wr');
  if (wrapper.classList.contains('sc') !== running) wrapper.classList.toggle('sc', running);
  setPanelText('sinfo', running ? `扫描中 · ${sc.stage}${sc.total ? ` ${sc.done}/${sc.total}` : ''} · ${sc.elapsed}s` : `${nRoots} 个目录 · ${S.D.length} 个会话`);
}

function renderProblemsButton() {
  const nw = datasetOverview().stats.warn, n = S.PR.length + nw, b = $('probBtn');
  b.hidden = !n; b.textContent = '⚠ 提示 ' + n;
  return nw;
}

/** 格式化当前正在上传文件的实际分片信息（标签文本与完整悬停说明） */
function formatUploadPartInfo(prog) {
  if (!prog || !prog.active_uploads) return {label: '', title: ''};
  const partCount = Number(prog.part_count || 0);
  const partParallel = Number(prog.part_parallel || 0);
  const partStreams = Number(prog.part_streams || 0);
  const activeUploads = Number(prog.active_uploads || 0);
  if (partCount > 1 && prog.part_size > 0) {
    const mb = prog.part_size / (1024 * 1024);
    const sizeText = mb >= 1 ? (Number.isInteger(mb) ? mb : mb.toFixed(1)) + 'MB' : sz(prog.part_size);
    return {
      label: ` · ${sizeText}×${partParallel}`,
      title: `进行中 ${activeUploads} 个文件（总分片流 ${partStreams}）｜主大文件分片 ${sizeText} · 共 ${partCount} 片 · 并发 ${partParallel}`,
    };
  }
  return {
    label: ' · 直传',
    title: `进行中 ${activeUploads} 个小文件（总并发流 ${partStreams}）｜单文件直传`,
  };
}

let pendingHiddenJob = null;
let pendingRafJob = null;
let pendingJobRaf = 0;

/** 按当前活动优先级选择运行日志来源：运行中任务 > 运行中扫描 > 最近一次活动日志 */
function pickActiveLog(scan, job) {
  if (job && !job.done) return S.jobLog || [];
  if (scan && scan.running) return S.scanLog || [];
  const scanLog = S.scanLog || [], jobLog = S.jobLog || [];
  if (scanLog.length && !jobLog.length) return scanLog;
  if (jobLog.length && !scanLog.length) return jobLog;
  const scanAt = Number(scan && scan.t0) || 0;
  const jobAt = Number(job && job.t0) || Number(job && job.id) || 0;
  return scanAt >= jobAt ? scanLog : jobLog;
}

/** 实际执行任务进度与日志 DOM 更新 */
function applyShowJob(j) {
  if (!j) return;
  const p = j.prog, name = {upload: '上传', verify: '快速校验', verify_deep: '深度校验'}[j.action];
  const hasLog = Array.isArray(j.log);
  const log = hasLog ? $('lg') : null, onlyErrors = hasLog ? $('onlye')?.checked : false;
  // 在任何 DOM 写入之前预先读取滚动位置，避免先写后读触发强制同步布局
  const preReadAtBottom = log && (j.log !== S.lastLogSource || onlyErrors !== S.lastLogOnly)
    ? log.scrollTop + log.clientHeight >= log.scrollHeight - 10
    : undefined;
  setPanelText('ptitle', (j.done ? '已完成 · ' : '') + name + ` · 完成 ${p.done_n}/${p.ds_n}` + (j.done ? '' : ` · 进行中 ${p.running}`) + ` · 成功 ${p.ok} 失败 ${p.fail}`);
  const pct = Math.max(0, Math.min(100, Number(p.pct || 0)));
  setPanelText('pct', pct.toFixed(1) + '%');
  const bar = $('bar1'), barScale = 'scaleX(' + (pct / 100).toFixed(4) + ')';
  if (bar.style.transform !== barScale) bar.style.transform = barScale;
  const running = !j.done, progressBar = bar.parentNode;
  if (progressBar.classList.contains('run') !== running) progressBar.classList.toggle('run', running);
  setPanelText('spd', j.done ? '—' : (p.rep_speed ? sz(p.rep_speed) : sz(p.speed)) + '/s');
  const partInfo = (!j.done && j.action === 'upload') ? formatUploadPartInfo(p) : {label: '', title: ''};
  setPanelText('spdPart', partInfo.label);
  const spdMetric = $('spdMetric');
  if (spdMetric && spdMetric.title !== partInfo.title) spdMetric.title = partInfo.title;
  setPanelText('sent', j.done ? '—' : sz(p.sent) + ' / ' + sz(p.total));
  setPanelText('fil', j.done ? '—' : `${p.fdone}/${p.ftotal} · ${p.files}/${p.total_files}`);
  setPanelText('eta', hms(p.elapsed) + ' / ' + (p.eta != null ? hms(p.eta) : '—'));
  setPanelText('pl', j.done ? '已结束 · 平均速度 ' + sz(p.avg) + '/s'
    : `${p.phase}${p.running > 1 ? ` · ${p.running} 个数据集并发` : ''} · 哈希 ${p.total ? (100 * p.hashed / p.total).toFixed(0) : 0}% · ${p.file || p.name}` + (p.raw ? ` ｜ ${p.raw}` : ''));
  if (hasLog) renderLog(j.log, preReadAtBottom);
}

/* 进度卡片 + 日志。j = /api/state.job */
/** 调度任务进度更新：后台标签页暂缓渲染，前台通过 requestAnimationFrame 合并同帧多次更新 */
function showJob(j) {
  if (!j) return;
  if (typeof document !== 'undefined' && document.hidden) {
    if (pendingJobRaf && typeof cancelAnimationFrame === 'function') {
      cancelAnimationFrame(pendingJobRaf);
      pendingJobRaf = 0;
    }
    pendingRafJob = null;
    pendingHiddenJob = j;
    return;
  }
  pendingHiddenJob = null;
  if (typeof requestAnimationFrame !== 'function') {
    applyShowJob(j);
    return;
  }
  pendingRafJob = j;
  if (pendingJobRaf) return;
  pendingJobRaf = requestAnimationFrame(() => {
    pendingJobRaf = 0;
    const nextJob = pendingRafJob;
    pendingRafJob = null;
    applyShowJob(nextJob);
  });
}

let pendingLogLines = null;

function getLogSelection() {
  return typeof window !== 'undefined' && typeof window.getSelection === 'function'
    ? window.getSelection()
    : null;
}

// 日志被选中时暂缓 DOM 更新，页面切回可见时再立即补刷后台暂存的最新进度。
if (typeof document !== 'undefined' && typeof document.addEventListener === 'function') {
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden && pendingHiddenJob) {
      const nextJob = pendingHiddenJob;
      pendingHiddenJob = null;
      applyShowJob(nextJob);
    }
  });
  document.addEventListener('selectionchange', () => {
    if (pendingLogLines === null) return;
    const selection = getLogSelection();
    const log = $('lg');
    const isInLog = node => !!node && (node === log || log.contains(node.nodeType === 1 ? node : node.parentNode));
    const selectingLog = selection && !selection.isCollapsed && selection.rangeCount &&
      (isInLog(selection.anchorNode) || isInLog(selection.focusNode));
    if (!selectingLog) {
      const lines = pendingLogLines;
      pendingLogLines = null;
      renderLog(lines);
    }
  });
}

const LOG_ERROR_RE = /✘|错误|失败/;
const LOG_KEY_RE = /▶|✔|✘|错误|失败|完成|总耗时|阶段占比|开始|结束|跳过|慢会话/;

/** 判定单行运行日志的展示样式类（错误 / 成功 / 阶段标题） */
function classifyLogLine(line) {
  const text = String(line || '');
  if (/✘|\[错误\]|失败/.test(text)) return 'e';
  if (/✔/.test(text)) return 'o';
  if (/▶ \[/.test(text)) return 'h';
  return '';
}

/** 按级别（all / err / key）与空格分隔关键字筛选日志行列表 */
function filterLogLines(lines, level, query) {
  const list = Array.isArray(lines) ? lines : [];
  const words = String(query || '').trim().toLowerCase().split(/\s+/).filter(Boolean);
  if (level === 'all' && !words.length) return list;
  return list.filter(line => {
    const text = String(line || '');
    if (level === 'err' && !LOG_ERROR_RE.test(text)) return false;
    if (level === 'key' && !LOG_KEY_RE.test(text)) return false;
    if (!words.length) return true;
    const lower = text.toLowerCase();
    return words.every(word => lower.includes(word));
  });
}

/** 增量渲染运行日志并按需保持自动滚动到底部（支持由调用方传入预读滚动位置） */
function renderLog(lines, preReadAtBottom) {
  const log = $('lg'), onlyErrors = $('onlye').checked;
  const previous = S.lastLogSource || [], next = Array.isArray(lines) ? lines : [];
  if (next === S.lastLogSource && onlyErrors === S.lastLogOnly) return;

  const selection = getLogSelection();
  if (selection && !selection.isCollapsed && selection.rangeCount) {
    const range = selection.getRangeAt(0);
    const anchor = selection.anchorNode, focus = selection.focusNode;
    const isInLog = node => !!node && (node === log || log.contains(node.nodeType === Node.ELEMENT_NODE ? node : node.parentNode));
    if (isInLog(anchor) || isInLog(focus)) {
      pendingLogLines = next;
      return;
    }
  }
  pendingLogLines = null;

  const isVisible = line => !onlyErrors || LOG_ERROR_RE.test(line);
  const createFragment = values => {
    const fragment = document.createDocumentFragment();
    for (const line of values) {
      if (!isVisible(line)) continue;
      const item = document.createElement('div');
      item.className = classifyLogLine(line);
      item.textContent = line;
      fragment.append(item);
    }
    return fragment;
  };

  const atBottom = preReadAtBottom !== undefined ? preReadAtBottom : (log.scrollTop + log.clientHeight >= log.scrollHeight - 10);
  const sameMode = onlyErrors === S.lastLogOnly;
  let updatedIncrementally = false;

  if (sameMode && previous.length) {
    let overlap = Math.min(previous.length, next.length);
    while (overlap > 0) {
      const offset = previous.length - overlap;
      let matches = true;
      for (let i = 0; i < overlap; i++) {
        if (previous[offset + i] !== next[i]) {
          matches = false;
          break;
        }
      }
      if (matches) break;
      overlap--;
    }

    if (overlap > 0) {
      const removeCount = previous.length - overlap;
      const visibleRemoved = onlyErrors ? previous.slice(0, removeCount).filter(isVisible).length : removeCount;
      for (let i = 0; i < visibleRemoved && log.firstElementChild; i++) log.firstElementChild.remove();
      log.append(createFragment(next.slice(overlap)));
      updatedIncrementally = true;
    }
  }

  if (!updatedIncrementally) log.replaceChildren(createFragment(next));
  S.lastLogSource = next;
  S.lastLogOnly = onlyErrors;
  if (atBottom) log.scrollTop = log.scrollHeight;
}

/* 独立带宽状态：指标实时刷新，最近一次并发调整常驻显示 */
const BW_STATE_LABEL = {
  idle: '等待任务', monitoring: '监控中', waiting: '等待上传',
  manual: '普通模式', holding: '保持并发',
  'increasing-files': '文件并发已增加',
  'increasing-parts': '分片并发已增加',
  'task-limited': '文件不足', 'limit-reached': '达到上限'
};
/** 高效更新面板节点文本：单文本节点时直接原地修改 nodeValue，避免重建 Text 节点 */
function setPanelText(id, value) {
  const el = $(id);
  if (!el) return;
  const text = String(value);
  const first = el.firstChild;
  if (first && first.nodeType === 3 && el.childNodes && el.childNodes.length === 1) {
    if (first.nodeValue !== text) first.nodeValue = text;
    return;
  }
  if (el.textContent !== text) el.textContent = text;
}

function setBandwidthText(id, value) {
  setPanelText(id, value);
}
/** 更新顶部带宽卡片显示（界面已移除该卡片时直接跳过） */
function renderBandwidth(b) {
  if (!b || !$('bandwidthCard')) return;
  const state = b.state || 'idle';
  const active = state !== 'idle';
  const enabled = b.enabled === true;
  setBandwidthText('bwState', active && !enabled ? '普通模式' : (BW_STATE_LABEL[state] || state));
  const stateEl = $('bwState');
  const stateClass = 'bw-state' + (active && enabled && !['waiting','manual','limit-reached','task-limited'].includes(state) ? ' running' : ['waiting','task-limited','limit-reached'].includes(state) ? ' waiting' : '');
  if (stateEl.className !== stateClass) stateEl.className = stateClass;
  setBandwidthText('bwSpeed', Number(b.current_mbps || 0).toFixed(1) + ' Mbps');
  setBandwidthText('bwTarget', !active ? '—' : !enabled ? '关闭' : (Number(b.target_mbps || 0) > 0 ? Number(b.target_mbps).toFixed(0) + ' Mbps' : '自动'));
  setBandwidthText('bwFiles', Number(b.active_files || 0) + ' / ' + Number(b.file_limit || 0));
  setBandwidthText('bwParts', String(Number(b.parallel || 0)));
  setBandwidthText('bwChange', b.change || (active ? '尚未发生并发调整' : '等待上传任务'));
  const card = $('bandwidthCard'), tuning = active && enabled;
  if (card.classList.contains('tuning') !== tuning) card.classList.toggle('tuning', tuning);
}
