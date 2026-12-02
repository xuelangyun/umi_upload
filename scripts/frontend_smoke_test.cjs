"use strict";

const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");

test("classic frontend scripts expose a working datasetOverview helper", () => {
  const context = vm.createContext({});
  const scripts = [
    "web/js/util.js",
    "web/js/api.js",
    "web/js/panel.js",
    "web/js/filters.js",
    "web/js/tables.js",
  ];

  for (const relativePath of scripts) {
    const filename = path.resolve(__dirname, "..", relativePath);
    vm.runInContext(fs.readFileSync(filename, "utf8"), context, {filename});
  }

  assert.equal(vm.runInContext("typeof datasetOverview", context), "function");
  assert.equal(vm.runInContext("typeof renderProblemsButton", context), "function");
  assert.equal(vm.runInContext("typeof renderFmtSeg", context), "function");
  const emptyMessages = JSON.parse(vm.runInContext(
    `JSON.stringify({
      noFilters: uploadRecordsEmptyMessage({}),
      activeStatus: uploadRecordsEmptyMessage({status: "成功"}),
      activeFormat: uploadRecordsEmptyMessage({fmt: "isuit"}),
      whitespaceOnly: uploadRecordsEmptyMessage({q: "   "}),
    })`,
    context,
  ));
  assert.deepEqual(emptyMessages, {
    noFilters: "暂无上传记录，完成上传任务后会显示在这里。",
    activeStatus: "没有符合当前筛选条件的上传记录，请调整条件或点击「清除」。",
    activeFormat: "没有符合当前筛选条件的上传记录，请调整条件或点击「清除」。",
    whitespaceOnly: "暂无上传记录，完成上传任务后会显示在这里。",
  });
  const imeChecks = JSON.parse(vm.runInContext(
    `JSON.stringify({
      nativeComposition: isImeConfirmation({isComposing: true, timeStamp: 100}, false, null),
      trackedComposition: isImeConfirmation({isComposing: false, timeStamp: 100}, true, null),
      eventBeforeCompositionEnd: isImeConfirmation({isComposing: false, timeStamp: 980}, false, 1000),
      eventJustAfterCompositionEnd: isImeConfirmation({isComposing: false, timeStamp: 1030}, false, 1000),
      eventOutsideGuardWindow: isImeConfirmation({isComposing: false, timeStamp: 1051}, false, 1000),
      ordinaryEnter: isImeConfirmation({isComposing: false, timeStamp: 1051}, false, null),
    })`,
    context,
  ));
  assert.deepEqual(imeChecks, {
    nativeComposition: true,
    trackedComposition: true,
    eventBeforeCompositionEnd: true,
    eventJustAfterCompositionEnd: true,
    eventOutsideGuardWindow: false,
    ordinaryEnter: false,
  });


  const rows = [
    {id: "1", fmt: "isuit", type: "normal", misplaced: "误放", date_warn: "日期不一致"},
    {id: "2", fmt: "umi_v3", type: "calibration"},
    {id: "3", fmt: "isuit", type: "normal"},
  ];
  vm.runInContext(
    `S.D = ${JSON.stringify(rows)}; S.datasetETag = '"snapshot-1"';`,
    context,
  );

  const first = JSON.parse(vm.runInContext("JSON.stringify(datasetOverview().stats)", context));
  assert.deepEqual(first, {total: 3, isuit: 2, umi_v3: 1, warn: 1, misplaced: 1});

  vm.runInContext(
    `S.D.push({id: "4", fmt: "umi_v3", type: "normal"}); S.datasetETag = '"snapshot-2"';`,
    context,
  );
  const next = JSON.parse(vm.runInContext("JSON.stringify(datasetOverview().stats)", context));
  assert.equal(next.total, 4);
  assert.equal(next.umi_v3, 2);
});


test("dashboard and configuration controls have programmatic accessible names", () => {
  const html = fs.readFileSync(path.resolve(__dirname, "..", "web/index.html"), "utf8");
  const labeledControls = [
    ["c_storage_type", "存储类型"],
    ["c_endpoint", "Endpoint"],
    ["c_ak", "Access Key ID"],
    ["c_sk", "Access Key Secret"],
    ["c_bucket", "ISuit-V3 桶"],
    ["c_bucket_umi", "UMI_v3 桶"],
    ["c_net_wait", "断网自动等待（分钟，0 = 不等待）"],
  ];

  for (const id of ["c_ds_jobs", "c_jobs", "c_parallel", "c_wan", "c_target_mbps", "c_auto_tune", "c_max_jobs", "c_max_parallel", "bandwidthCard", "city", "room", "prtp", "fullscan", "padroom"]) {
    assert.ok(!html.includes(`id="${id}"`), `Removed control still present: ${id}`);
  }
  assert.ok(!html.includes('<header class="appbar">'));
  assert.ok(!html.includes('data-k="order"'));
  assert.ok(!html.includes('<b>数据源</b>'));
  assert.ok(!html.includes('data-v="folder"'));
  assert.ok(!html.includes('data-v="slice"'));

  const mainCode = fs.readFileSync(path.resolve(__dirname, "..", "web/js/main.js"), "utf8");
  const panelCode = fs.readFileSync(path.resolve(__dirname, "..", "web/js/panel.js"), "utf8");
  const cssCode = fs.readFileSync(path.resolve(__dirname, "..", "web/css/app.css"), "utf8");
  assert.ok(mainCode.includes("api('/api/scan', {full: true})"));
  assert.ok(!mainCode.includes("fullscan") && !mainCode.includes("padroom") && !mainCode.includes("prt("));
  assert.ok(!panelCode.includes("function prt("));
  assert.match(html, /<div class="card-h">[\s\S]*id="bkInfo"[\s\S]*<\/div>\s*<div class="chips" id="roots"><\/div>/);
  assert.match(html, /<div class="card pp" id="pp">[\s\S]*<div class="pp-actions" role="toolbar" aria-label="系统操作">[\s\S]*href="\/api\/export"[\s\S]*data-act="openConfig"[\s\S]*data-act="shutdown"/);
  assert.ok(cssCode.includes("container-type:inline-size"));
  assert.ok(cssCode.includes("@container (max-width:560px)"));

  for (const [id, label] of labeledControls) {
    assert.match(html, new RegExp(`<label\\s+for="${id}">${label}<\\/label>`));
    assert.match(html, new RegExp(`<(?:input|select)\\b[^>]*\\bid="${id}"[^>]*>`));
  }

  const ariaLabeledControls = [
    ["select", "ft", "数据类型筛选"],
    ["select", "fs", "状态筛选"],
    ["select", "fd", "设备筛选"],
    ["select", "fe", "采集日期筛选"],
    ["select", "fo", "人员筛选"],
    ["input", "fk", "任务名筛选"],
    ["input", "fc", "地点筛选"],
    ["input", "q", "关键字筛选"],
    ["select", "ps", "每页条数"],
    ["select", "vsel", "选择相机视频"],
    ["select", "c_profile_select", "配置方案"],
    ["input", "c_profile_name", "新配置名称"],
    ["select", "mlLevel", "日志级别筛选"],
    ["input", "mlQuery", "日志关键字过滤"],
  ];

  for (const [tagName, id, label] of ariaLabeledControls) {
    const control = html.match(new RegExp(`<${tagName}\\b[^>]*\\bid="${id}"[^>]*>`));
    assert.ok(control, `Missing ${tagName}#${id}`);
    assert.match(control[0], new RegExp(`\\baria-label="${label}"`));
  }

  assert.match(html, /data-act="openFullLog"/);
  assert.match(html, /<button\b[^>]*aria-label="上一页"[^>]*data-act="page"/);
  assert.match(html, /<button\b[^>]*aria-label="下一页"[^>]*data-act="page"/);
  assert.match(html, /<div class="tabs" role="group" aria-label="页面视图">/);
  assert.match(html, /<div class="pp-actions" role="toolbar" aria-label="系统操作">/);
});


test("native modal dialogs expose names, handle closedby/cancel, and wire popover tooltips", async () => {
  const html = fs.readFileSync(path.resolve(__dirname, "..", "web/index.html"), "utf8");
  const dialogs = fs.readFileSync(path.resolve(__dirname, "..", "web/js/dialogs.js"), "utf8");
  const dismissibleModals = [
    ["mb", "mbTitle"],
    ["mg", "mgTitle"],
    ["mm", "mmTitle"],
    ["vm", "vtitle"],
    ["mp", "mpTitle"],
    ["ml", "mlTitle"],
    ["mc", "mcTitle"],
  ];

  for (const [modalId, titleId] of dismissibleModals) {
    assert.match(html, new RegExp('<dialog class="modal" id="' + modalId + '" aria-labelledby="' + titleId + '" closedby="any">'));
    assert.match(html, new RegExp('<h3 id="' + titleId + '">[^<]+</h3>'));
  }
  assert.match(html, /<dialog class="modal solid" id="bye" aria-labelledby="byeTitle" closedby="none">/);
  assert.match(html, /<h3 id="byeTitle">[^<]+<\/h3>/);
  assert.doesNotMatch(html, /role="dialog"|aria-modal="true"/);

  const attrs = {role: null};
  const modalAttrs = new Map();
  const modalListeners = {};
  const modal = {
    id: "test",
    open: false,
    showModalCalls: 0,
    closeCalls: 0,
    classList: {contains: name => name === "modal"},
    hasAttribute: name => modalAttrs.has(name),
    setAttribute: (name, value) => modalAttrs.set(name, value),
    removeAttribute: name => modalAttrs.delete(name),
    getAnimations: () => [],
    addEventListener(type, handler) { modalListeners[type] = handler; },
    showModal() { this.open = true; this.showModalCalls++; },
    close() { this.open = false; this.closeCalls++; },
  };
  const byeAttrs = new Map();
  const byeListeners = {};
  const byeModal = {
    id: "bye",
    open: false,
    classList: {contains: name => name === "modal" || name === "solid"},
    hasAttribute: name => byeAttrs.has(name),
    setAttribute: (name, value) => byeAttrs.set(name, value),
    removeAttribute: name => byeAttrs.delete(name),
    addEventListener(type, handler) { byeListeners[type] = handler; },
    showModal() { this.open = true; },
    close() { this.open = false; },
  };

  const triggerAttrs = new Map([["interestfor", "tip-export"]]);
  const trigger = {
    textContent: "导出",
    getAttribute: name => triggerAttrs.get(name) ?? null,
    hasAttribute: name => triggerAttrs.has(name),
    setAttribute: (name, value) => triggerAttrs.set(name, value),
  };
  const tip = {
    id: "tip-export",
    textContent: "导出上传记录",
    getAttribute: name => attrs[name] ?? null,
    setAttribute: (name, value) => { attrs[name] = value; },
  };

  const document = {
    addEventListener() {},
    querySelectorAll(selector) {
      if (selector === "dialog.modal") return [modal, byeModal];
      if (selector === 'dialog.modal[closedby="any"]') return [modal];
      if (selector === "[interestfor]") return [trigger];
      return [];
    },
  };
  const elements = {test: modal, bye: byeModal, "tip-export": tip};
  const context = vm.createContext({
    document,
    setTimeout,
    clearTimeout,
    HTMLButtonElement: {prototype: {}},
    HTMLElement: {prototype: {}},
    CSS: {supports: () => false},
    $: id => elements[id] || {addEventListener() {}},
  });
  vm.runInContext(dialogs, context, {filename: "web/js/dialogs.js"});

  context.openModal("test");
  assert.equal(modal.open, true);
  assert.equal(modal.showModalCalls, 1);

  await context.closeModal("test");
  assert.equal(modal.open, false);
  assert.equal(modal.closeCalls, 1);

  let byePrevented = false;
  byeListeners.cancel({preventDefault() { byePrevented = true; }});
  assert.equal(byePrevented, true);

  assert.equal(attrs.role, "tooltip");
  assert.equal(triggerAttrs.get("aria-describedby"), "tip-export");
});


test("data table sorting and selection controls are keyboard and screen-reader accessible", () => {
  const tables = fs.readFileSync(path.resolve(__dirname, "..", "web/js/tables.js"), "utf8");
  const main = fs.readFileSync(path.resolve(__dirname, "..", "web/js/main.js"), "utf8");

  assert.ok(tables.includes('<caption class="sr-only">数据集列表。可排序列可通过列标题按钮排序；再次操作可切换排序方向。</caption>'));
  assert.ok(tables.includes('<button type="button" class="th-sort" data-act="sort"'));
  assert.ok(tables.includes('aria-label="按${esc(c[0])}排序"'));
  assert.ok(tables.includes('aria-sort="${direction}"'));
  assert.ok(tables.includes('<span aria-hidden="true">${sorted ?'));
  assert.ok(!tables.includes('tabindex="0"'));
  assert.ok(tables.includes('aria-label="全选当前筛选结果"'));
  assert.ok(tables.includes('aria-label="选择会话 ${esc(r.name)}"'));

  assert.ok(main.includes("button.th-sort"));
  assert.ok(main.includes("event.detail === 0"));
  assert.ok(!main.includes("$('tb').addEventListener('keydown'"));
});


test("dataset filtering caches results and selection counts stay incremental", () => {
  const context = vm.createContext({});
  const scripts = [
    "web/js/util.js",
    "web/js/api.js",
    "web/js/panel.js",
    "web/js/filters.js",
    "web/js/tables.js",
  ];

  for (const relativePath of scripts) {
    const filename = path.resolve(__dirname, "..", relativePath);
    vm.runInContext(fs.readFileSync(filename, "utf8"), context, {filename});
  }

  const rows = [
    {
      id: "1", fmt: "isuit", type: "normal", device: "D001", cap_date: "2026-11-24",
      operator: "Bob", task: "Box Sort", sub_task: "A", name: "session-A",
      source: "C:\\data\\isuit", rel: "C:/data/isuit", location: "LA",
      device_sn: "SN001", up_state: "未上传", start: 1, size: 10, duration: 20,
    },
    {
      id: "2", fmt: "umi_v3", type: "normal", device: "D002", cap_date: "2026-11-24",
      operator: "Alice", task: "Medicine Check", sub_task: "B", name: "session-B",
      source: "D:\\data\\umi", rel: "D:/data/umi", location: "LA",
      device_sn: "SN002", up_state: "未上传", start: 2, size: 20, duration: 30,
    },
    {
      id: "3", fmt: "umi_v3", type: "calibration", device: "D002", cap_date: "2026-11-24",
      operator: "Alice", task: "Calibration", sub_task: "C", name: "session-C",
      source: "D:\\data\\calibration", rel: "D:/data/calibration", location: "LA",
      device_sn: "SN002", up_state: "已上传", start: 3, size: 5, duration: 10,
    },
  ];

  vm.runInContext(
    "S.D = " + JSON.stringify(rows) +
      "; S.F = {fmt:'',type:'',device:'',cap_date:'',operator:'',task:'',location:'',status:'',q:''};" +
      "S.datasetETag = '\"snapshot-1\"'; S.sortK = 'start'; S.sortD = -1;",
    context,
  );

  assert.deepEqual(
    JSON.parse(vm.runInContext("JSON.stringify(rows().map(row => row.id))", context)),
    ["3", "2", "1"],
  );
  assert.equal(vm.runInContext("rows() === rows()", context), true);

  vm.runInContext("firstOverview = datasetOverview()", context);
  assert.deepEqual(
    JSON.parse(vm.runInContext("JSON.stringify(firstOverview.facets)", context)),
    {
      device: ["D001", "D002"],
      cap_date: ["2026-11-24"],
      operator: ["Alice", "Bob"],
    },
  );
  assert.equal(vm.runInContext("datasetOverview() === firstOverview", context), true);
  const firstRows = vm.runInContext("rows()", context);
  vm.runInContext(
    "S.D = S.D.map(row => row.id === '1' ? {...row, device:'D003', operator:'Carol'} : row);",
    context,
  );
  const nextRows = vm.runInContext("rows()", context);
  assert.notEqual(nextRows, firstRows);
  assert.equal(nextRows.find(row => row.id === '1').device, "D003");
  vm.runInContext("nextOverview = datasetOverview()", context);
  assert.notEqual(vm.runInContext("nextOverview", context), vm.runInContext("firstOverview", context));
  assert.deepEqual(
    JSON.parse(vm.runInContext("JSON.stringify(nextOverview.facets)", context)),
    {
      device: ["D002", "D003"],
      cap_date: ["2026-11-24"],
      operator: ["Alice", "Carol"],
    },
  );

  vm.runInContext("S.F.q = " + JSON.stringify("alice medicine"), context);
  assert.deepEqual(
    JSON.parse(vm.runInContext("JSON.stringify(rows().map(row => row.id))", context)),
    ["2"],
  );

  vm.runInContext("S.F.q = " + JSON.stringify("C:\\data"), context);
  assert.deepEqual(
    JSON.parse(vm.runInContext("JSON.stringify(rows().map(row => row.id))", context)),
    ["1"],
  );

  vm.runInContext(
    "S.F = {fmt:'',type:'',device:'',cap_date:'',operator:'',task:'',location:'',status:'',q:''};" +
      "setRowSelected('2', true); setRowSelected('3', true);",
    context,
  );
  assert.deepEqual(
    JSON.parse(vm.runInContext("JSON.stringify(getSelectionStats())", context)),
    {umiNormal: 1, umiCalibration: 1},
  );

  vm.runInContext("setRowSelected('2', false)", context);
  assert.deepEqual(
    JSON.parse(vm.runInContext("JSON.stringify(getSelectionStats())", context)),
    {umiNormal: 0, umiCalibration: 1},
  );

  vm.runInContext("pruneSelection(new Map([['1', true]]))", context);
  assert.deepEqual(
    JSON.parse(vm.runInContext("JSON.stringify(getSelectionStats())", context)),
    {umiNormal: 0, umiCalibration: 0},
  );
  assert.equal(vm.runInContext("S.sel.size", context), 0);

  vm.runInContext("setRowSelected('3', true); clearSelection()", context);
  assert.equal(vm.runInContext("S.sel.size", context), 0);
});


test("log rendering appends rolling updates without rebuilding existing rows", () => {
  const log = {
    children: [],
    scrollTop: 0,
    clientHeight: 100,
    scrollHeight: 0,
    appendCalls: 0,
    replaceCalls: 0,
    get firstElementChild() { return this.children[0] || null; },
    append(fragment) {
      this.appendCalls++;
      this.children.push(...fragment.children);
      this.scrollHeight = this.children.length * 20;
    },
    replaceChildren(fragment) {
      this.replaceCalls++;
      this.children = [...fragment.children];
      this.scrollHeight = this.children.length * 20;
    },
  };
  const onlyErrors = {checked: false};
  const document = {
    getElementById: id => id === "lg" ? log : onlyErrors,
    createDocumentFragment() {
      return {children: [], append(element) { this.children.push(element); }};
    },
    createElement() {
      return {
        className: "",
        textContent: "",
        remove() {
          const index = log.children.indexOf(this);
          if (index >= 0) log.children.splice(index, 1);
          log.scrollHeight = log.children.length * 20;
        },
      };
    },
  };
  const context = vm.createContext({
    document,
    $: id => id === "lg" ? log : onlyErrors,
  });

  for (const relativePath of ["web/js/util.js", "web/js/panel.js"]) {
    const filename = path.resolve(__dirname, "..", relativePath);
    vm.runInContext(fs.readFileSync(filename, "utf8"), context, {filename});
  }

  vm.runInContext('renderLog(["first", "错误"])', context);
  assert.deepEqual(log.children.map(item => item.textContent), ["first", "错误"]);
  assert.equal(log.replaceCalls, 1);

  vm.runInContext("renderLog(S.lastLogSource)", context);
  assert.equal(log.replaceCalls, 1);

  vm.runInContext('renderLog(["错误", "second"])', context);
  assert.deepEqual(log.children.map(item => item.textContent), ["错误", "second"]);
  assert.equal(log.replaceCalls, 1);

  onlyErrors.checked = true;
  vm.runInContext("renderLog(S.lastLogSource)", context);
  assert.deepEqual(log.children.map(item => item.textContent), ["错误"]);
  assert.equal(log.replaceCalls, 2);

  vm.runInContext('renderLog(["second", "失败"])', context);
  assert.deepEqual(log.children.map(item => item.textContent), ["失败"]);
  assert.equal(log.replaceCalls, 2);
});


test("all-rows mode is wired through the table and upload-history API", () => {
  const html = fs.readFileSync(path.resolve(__dirname, "..", "web/index.html"), "utf8");
  const tables = fs.readFileSync(path.resolve(__dirname, "..", "web/js/tables.js"), "utf8");
  const api = fs.readFileSync(path.resolve(__dirname, "..", "umi/api.go"), "utf8");

  assert.ok(html.includes('<option value="all" selected>全部</option>'));
  assert.ok(tables.includes("Number.isFinite(ps) ? S.R.slice(S.page * ps, (S.page + 1) * ps) : S.R"));
  assert.ok(tables.includes("button.hidden = !Number.isFinite(ps)"));
  assert.ok(api.includes('allRows := q.Get("ps") == "all"'));
  assert.ok(api.includes('ORDER BY start_time DESC, id DESC", args...)'));
  assert.ok(api.includes("LIMIT ? OFFSET ?"));
});

test("unchanged table data skips repeated DOM rebuilds", () => {
  const context = vm.createContext({});
  for (const relativePath of ["web/js/util.js", "web/js/filters.js", "web/js/tables.js"]) {
    const filename = path.resolve(__dirname, "..", relativePath);
    vm.runInContext(fs.readFileSync(filename, "utf8"), context, {filename});
  }

  const rows = [{id: "1"}, {id: "2"}];
  vm.runInContext("rowsRef = " + JSON.stringify(rows), context);

  assert.equal(vm.runInContext("shouldRenderTable(1, rowsRef, 0, Infinity, 0)", context), true);
  assert.equal(vm.runInContext("shouldRenderTable(1, rowsRef, 0, Infinity, 0)", context), false);
  assert.equal(vm.runInContext("shouldRenderTable(1, rowsRef, 1, Infinity, 0)", context), true);
  assert.equal(vm.runInContext("shouldRenderTable(1, rowsRef, 1, 100, 0)", context), true);
  assert.equal(vm.runInContext("shouldRenderTable(1, rowsRef, 1, 100, 1)", context), true);
  assert.equal(vm.runInContext("shouldRenderTable(2, rowsRef, 1, 100, 1)", context), true);
  assert.equal(vm.runInContext("shouldRenderTable(2, rowsRef, 1, 100, 1)", context), false);
});

test("MK_UMI and MK_MK helpers and filter options are registered", () => {
  const html = fs.readFileSync(path.resolve(__dirname, "..", "web/index.html"), "utf8");
  assert.ok(html.includes('<option value="MK_UMI">MK_UMI</option>'));
  assert.ok(html.includes('<option value="MK_MK">MK_MK</option>'));

  const context = vm.createContext({});
  const filename = path.resolve(__dirname, "..", "web/js/util.js");
  vm.runInContext(fs.readFileSync(filename, "utf8"), context, {filename});

  const checks = JSON.parse(vm.runInContext(
    `JSON.stringify({
      lblNormal: typeLabel("normal"),
      lblMKUMI: typeLabel("MK_UMI"),
      lblMKMK: typeLabel("MK_MK"),
      manNormal: isManagedType("normal"),
      manCalib: isManagedType("calibration"),
      manMKUMI: isManagedType("MK_UMI"),
      manMKMK: isManagedType("MK_MK"),
      capMK: capOf("mech_mind/PRT_WX_room004/393栋301_PRT_WX_room004/2026-11-27/20261127_160927_卧室3床头柜1"),
      capMKDir: capOf("mech_mind/PRT_WX_room004/2026-11-27/taskA"),
      capISuit: capOf("mech_umi/PRT_WX_room002/ISuit-V3_2026-11-27-16-37-43"),
    })`,
    context,
  ));
  assert.deepEqual(checks, {
    lblNormal: "常规",
    lblMKUMI: "MK_UMI",
    lblMKMK: "MK_MK",
    manNormal: true,
    manCalib: true,
    manMKUMI: false,
    manMKMK: false,
    capMK: "2026-11-27",
    capMKDir: "2026-11-27",
    capISuit: "2026-11-27",
  });
});

test("speculation rules, LCP loading hints, tooltips, containment, and chunked yielding are configured", async () => {
  const html = fs.readFileSync(path.resolve(__dirname, "..", "web/index.html"), "utf8");
  const css = fs.readFileSync(path.resolve(__dirname, "..", "web/css/app.css"), "utf8");
  const utilCode = fs.readFileSync(path.resolve(__dirname, "..", "web/js/util.js"), "utf8");
  const tablesCode = fs.readFileSync(path.resolve(__dirname, "..", "web/js/tables.js"), "utf8");

  assert.match(html, /<link rel="stylesheet" href="\/static\/css\/app\.css" fetchpriority="high">/);
  assert.match(html, /<video id="vplayer" controls preload="none"><\/video>/);
  assert.match(html, /<a class="btn icon" href="\/api\/export" download interestfor="tip-export">/);
  assert.match(html, /<script src="\/static\/js\/util\.js" defer><\/script>/);
  assert.match(html, /<script src="\/static\/js\/dialogs\.js" defer fetchpriority="low"><\/script>/);
  assert.match(html, /<script src="\/static\/js\/video\.js" defer fetchpriority="low"><\/script>/);

  const specMatch = html.match(/<script type="speculationrules">\s*([\s\S]*?)\s*<\/script>/);
  assert.ok(specMatch, "Missing speculationrules script");
  const rules = JSON.parse(specMatch[1]);
  assert.equal(rules.prefetch[0].eagerness, "moderate");
  assert.ok(JSON.stringify(rules.prefetch[0].where).includes("/api/*"));
  assert.ok(JSON.stringify(rules.prefetch[0].where).includes("[download], .no-prefetch"));

  for (const id of ["tip-export", "tip-config", "tip-shutdown", "tip-mv", "tip-umv", "tip-mvback", "tip-xls", "tip-groups", "tip-vprev", "tip-vnext"]) {
    assert.ok(html.includes(`interestfor="${id}"`), `Missing trigger for ${id}`);
    assert.ok(html.includes(`id="${id}" class="tip" popover="hint" role="tooltip"`), `Missing popover tip ${id}`);
  }

  assert.ok(css.includes("@starting-style"));
  assert.ok(css.includes("transition-behavior:allow-discrete"));
  assert.ok(css.includes("overscroll-behavior:contain"));
  assert.ok(css.includes("@supports(position-area:block-start)"));
  assert.ok(css.includes("@supports(container-type:anchored)"));
  assert.ok(css.includes("content-visibility:auto"));

  let usedSchedulerYield = false;
  const ctxWithScheduler = vm.createContext({
    setTimeout,
    scheduler: {yield: () => { usedSchedulerYield = true; return Promise.resolve("yielded"); }},
  });
  vm.runInContext(utilCode, ctxWithScheduler);
  assert.equal(await ctxWithScheduler.yieldToMain(), "yielded");
  assert.equal(usedSchedulerYield, true);

  const ctxFallback = vm.createContext({setTimeout});
  vm.runInContext(utilCode, ctxFallback);
  await ctxFallback.yieldToMain();

  const ctxChunked = vm.createContext({setTimeout});
  vm.runInContext(utilCode, ctxChunked);
  vm.runInContext(tablesCode, ctxChunked);
  const appendedChunks = [];
  const mockTbody = {
    isConnected: true,
    insertAdjacentHTML(_pos, chunk) { appendedChunks.push(chunk); },
  };
  const items = Array.from({length: 205}, (_, index) => index);
  const token = vm.runInContext("++tableRenderToken", ctxChunked);
  await ctxChunked.renderTableRowsChunked(mockTbody, items, item => `<tr><td>${item}</td></tr>`, token);
  assert.equal(appendedChunks.length, 3);

  assert.ok(html.includes('id="spdPart"'));
  const ctxPanel = vm.createContext({});
  vm.runInContext(fs.readFileSync(path.resolve(__dirname, "..", "web/js/util.js"), "utf8"), ctxPanel);
  vm.runInContext(fs.readFileSync(path.resolve(__dirname, "..", "web/js/panel.js"), "utf8"), ctxPanel);
  const partDisplay = JSON.parse(vm.runInContext(
    `JSON.stringify({
      idle: formatUploadPartInfo({active_uploads: 0}),
      direct: formatUploadPartInfo({active_uploads: 2, part_streams: 2, part_size: 2097152, part_count: 1, part_parallel: 1}),
      multi: formatUploadPartInfo({active_uploads: 3, part_streams: 10, part_size: 22020096, part_count: 98, part_parallel: 8}),
    })`,
    ctxPanel,
  ));
  assert.deepEqual(partDisplay.idle, {label: "", title: ""});
  assert.equal(partDisplay.direct.label, " · 直传");
  assert.equal(partDisplay.multi.label, " · 21MB×8");
  assert.ok(partDisplay.multi.title.includes("共 98 片"));
  assert.ok(css.includes("transform:scaleX(0)"));
  assert.ok(!css.includes("@keyframes st"));
  assert.ok(fs.readFileSync(path.resolve(__dirname, "..", "web/js/panel.js"), "utf8").includes("bar.style.transform"));
});

test("hidden tabs defer progress DOM updates until visibility returns", () => {
  const listeners = {};
  let hidden = true;
  const bar = {style: {transform: ""}, parentNode: {classList: {contains: () => false, toggle() {}}}};
  const lg = {scrollTop: 0, clientHeight: 100, scrollHeight: 100, children: [], replaceChildren() {}};
  const onlye = {checked: false};
  const nodes = {bar1: bar, lg, onlye, spdMetric: {title: ""}};
  const getNode = id => nodes[id] || (nodes[id] = {textContent: "", style: {}, classList: {contains: () => false, toggle() {}}});

  const context = vm.createContext({
    document: {
      get hidden() { return hidden; },
      getElementById: getNode,
      addEventListener(type, fn) { listeners[type] = fn; },
      createDocumentFragment() { return {children: [], append(el) { this.children.push(el); }}; },
      createElement() { return {className: "", textContent: ""}; },
    },
  });
  vm.runInContext(fs.readFileSync(path.resolve(__dirname, "..", "web/js/util.js"), "utf8"), context);
  vm.runInContext(fs.readFileSync(path.resolve(__dirname, "..", "web/js/panel.js"), "utf8"), context);

  context.showJob({
    action: "upload",
    done: false,
    log: [],
    prog: {pct: 42.5, done_n: 0, ds_n: 1, running: 1, ok: 0, fail: 0, sent: 10, total: 20, elapsed: 1, files: 0, total_files: 1, fdone: 0, ftotal: 1, hashed: 0, speed: 100, avg: 100, name: "ds1"},
  });
  assert.equal(getNode("pct").textContent, "");
  assert.equal(bar.style.transform, "");

  hidden = false;
  listeners.visibilitychange();
  assert.equal(getNode("pct").textContent, "42.5%");
  assert.equal(bar.style.transform, "scaleX(0.4250)");
});

test("progress containment CSS, in-place nodeValue updates, and rAF coalescing work", () => {
  const css = fs.readFileSync(path.resolve(__dirname, "..", "web/css/app.css"), "utf8");
  assert.ok(css.includes(".pp,.metric,.status-line,#lg{contain:layout style paint}"));
  assert.ok(css.includes(".pct,.metric b{font-variant-numeric:tabular-nums}"));

  let textNodeWrites = 0;
  let textContentWrites = 0;
  const textNode = {nodeType: 3, _val: "old"};
  Object.defineProperty(textNode, "nodeValue", {
    get() { return this._val; },
    set(v) { textNodeWrites++; this._val = v; },
  });
  const fastPctNode = {
    firstChild: textNode,
    childNodes: [textNode],
    set textContent(_v) { textContentWrites++; },
    get textContent() { return textNode._val; },
  };
  const bar = {style: {transform: ""}, parentNode: {classList: {contains: () => false, toggle() {}}}};
  const lg = {scrollTop: 0, clientHeight: 100, scrollHeight: 100, children: [], replaceChildren() {}};
  const nodes = {pct: fastPctNode, bar1: bar, lg, onlye: {checked: false}, spdMetric: {title: ""}};
  const getNode = id => nodes[id] || (nodes[id] = {textContent: "", style: {}, classList: {contains: () => false, toggle() {}}});

  let scheduled = [];
  const context = vm.createContext({
    document: {
      hidden: false,
      getElementById: getNode,
      addEventListener() {},
      createDocumentFragment() { return {children: [], append(el) { this.children.push(el); }}; },
      createElement() { return {className: "", textContent: ""}; },
    },
    requestAnimationFrame(cb) { scheduled.push(cb); return scheduled.length; },
    cancelAnimationFrame() {},
  });
  vm.runInContext(fs.readFileSync(path.resolve(__dirname, "..", "web/js/util.js"), "utf8"), context);
  vm.runInContext(fs.readFileSync(path.resolve(__dirname, "..", "web/js/panel.js"), "utf8"), context);

  context.setPanelText("pct", "12.3%");
  context.setPanelText("pct", "12.3%");
  assert.equal(textNodeWrites, 1);
  assert.equal(textContentWrites, 0);

  const mkJob = pct => ({
    action: "upload",
    done: false,
    log: [],
    prog: {pct, done_n: 0, ds_n: 1, running: 1, ok: 0, fail: 0, sent: 10, total: 20, elapsed: 1, files: 0, total_files: 1, fdone: 0, ftotal: 1, hashed: 0, speed: 100, avg: 100, name: "ds1"},
  });
  context.showJob(mkJob(20.0));
  context.showJob(mkJob(48.0));
  assert.equal(scheduled.length, 1);
  scheduled[0]();
  assert.equal(textNode._val, "48.0%");
  assert.equal(bar.style.transform, "scaleX(0.4800)");
});

test("pickActiveLog switches between active jobs, scans, and recent history", () => {
  const bar = {style: {transform: ""}, parentNode: {classList: {contains: () => false, toggle() {}}}};
  const lg = {scrollTop: 0, clientHeight: 100, scrollHeight: 100, children: ["existing"], replaceChildren() { this.children = ["replaced"]; }};
  const nodes = {bar1: bar, lg, onlye: {checked: false}, spdMetric: {title: ""}};
  const getNode = id => nodes[id] || (nodes[id] = {textContent: "", style: {}, classList: {contains: () => false, toggle() {}}});
  const context = vm.createContext({
    document: {
      hidden: false,
      getElementById: getNode,
      addEventListener() {},
      createDocumentFragment() { return {children: [], append(el) { this.children.push(el); }}; },
      createElement() { return {className: "", textContent: ""}; },
    },
  });
  vm.runInContext(fs.readFileSync(path.resolve(__dirname, "..", "web/js/util.js"), "utf8"), context);
  vm.runInContext(fs.readFileSync(path.resolve(__dirname, "..", "web/js/panel.js"), "utf8"), context);

  vm.runInContext(`
    S.scanLog = ["[10:00:00] [扫描] ✔ 扫描完成：总耗时 120ms"];
    S.jobLog = ["[09:00:00] 上传结束"];
  `, context);
  assert.equal(JSON.parse(vm.runInContext(
    `JSON.stringify(pickActiveLog({running: false, t0: 200}, {done: true, t0: 100, id: "100"}))`,
    context,
  ))[0], "[10:00:00] [扫描] ✔ 扫描完成：总耗时 120ms");
  assert.equal(JSON.parse(vm.runInContext(
    `JSON.stringify(pickActiveLog({running: true, t0: 50}, {done: true, t0: 300, id: "300"}))`,
    context,
  ))[0], "[10:00:00] [扫描] ✔ 扫描完成：总耗时 120ms");
  assert.equal(JSON.parse(vm.runInContext(
    `JSON.stringify(pickActiveLog({running: true, t0: 200}, {done: false, t0: 100, id: "100"}))`,
    context,
  ))[0], "[09:00:00] 上传结束");
  assert.equal(JSON.parse(vm.runInContext(
    `JSON.stringify(pickActiveLog({running: false, t0: 50}, {done: true, t0: 300, id: "300"}))`,
    context,
  ))[0], "[09:00:00] 上传结束");

  context.showJob({
    action: "upload",
    done: true,
    prog: {pct: 100, done_n: 1, ds_n: 1, running: 0, ok: 1, fail: 0, sent: 10, total: 10, elapsed: 1, files: 1, total_files: 1, fdone: 1, ftotal: 1, hashed: 10, speed: 10, avg: 10, name: "ds1"},
  });
  assert.deepEqual(lg.children, ["existing"]);
});

test("classifyLogLine and filterLogLines filter full-log entries by level and multi-word query", () => {
  const context = vm.createContext({});
  vm.runInContext(fs.readFileSync(path.resolve(__dirname, "..", "web/js/util.js"), "utf8"), context);
  vm.runInContext(fs.readFileSync(path.resolve(__dirname, "..", "web/js/panel.js"), "utf8"), context);

  const lines = [
    "[10:00:00] ▶ [1/2] task_a [ISuit → 桶 hw]",
    "[10:00:01] upload file_a.bin 10MB",
    "[10:00:02] ✘ task_a 失败：超时",
    "[10:00:03] ✔ task_a 完成",
  ];
  assert.deepEqual(
    JSON.parse(vm.runInContext(`JSON.stringify(${JSON.stringify(lines)}.map(classifyLogLine))`, context)),
    ["h", "", "e", "o"],
  );
  assert.equal(JSON.parse(vm.runInContext(`JSON.stringify(filterLogLines(${JSON.stringify(lines)}, "all", ""))`, context)).length, 4);
  assert.deepEqual(
    JSON.parse(vm.runInContext(`JSON.stringify(filterLogLines(${JSON.stringify(lines)}, "err", ""))`, context)),
    ["[10:00:02] ✘ task_a 失败：超时"],
  );
  assert.deepEqual(
    JSON.parse(vm.runInContext(`JSON.stringify(filterLogLines(${JSON.stringify(lines)}, "key", ""))`, context)),
    [lines[0], lines[2], lines[3]],
  );
  assert.deepEqual(
    JSON.parse(vm.runInContext(`JSON.stringify(filterLogLines(${JSON.stringify(lines)}, "all", "TASK_A 超时"))`, context)),
    ["[10:00:02] ✘ task_a 失败：超时"],
  );
});
