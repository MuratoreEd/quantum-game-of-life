(() => {
  const CELL = 10; // px per cell

  let gridWidth = 120;
  let gridHeight = 80;

  // --- Canvas setup ---
  const canvas = document.getElementById('canvas');
  const ctx = canvas.getContext('2d');

  function resizeCanvas() {
    canvas.width = gridWidth * CELL;
    canvas.height = gridHeight * CELL;
  }

  // grid[y][x] = 0|1 (classical alive/dead)
  let grid = [];

  function initGrid() {
    grid = Array.from({ length: gridHeight }, () => new Uint8Array(gridWidth));
  }

  // ---- Quantum state ----
  let qGrid = {};          // "x,y" -> amplitude float [0,1]
  let entangledCells = {}; // "x,y" -> {partner: "x,y", mode: "correlated"|"anti-correlated"}

  // ---- Colors ----
  const COLOR_ALIVE = '#c8ffd4';
  const COLOR_DEAD  = '#1a1a2e';
  const COLOR_GRID  = '#1f2937';
  const COLOR_ENT_CORR = '#00e5ff';
  const COLOR_ENT_ANTI = '#ff7043';

  function superposedColor(amp) {
    const l = Math.round(10 + amp * 58);
    return `hsl(270, 78%, ${l}%)`;
  }

  // ---- Rendering ----
  function renderFull() {
    ctx.fillStyle = COLOR_DEAD;
    ctx.fillRect(0, 0, canvas.width, canvas.height);

    for (let y = 0; y < gridHeight; y++) {
      for (let x = 0; x < gridWidth; x++) {
        const key = `${x},${y}`;
        if (qGrid[key] !== undefined) {
          ctx.fillStyle = superposedColor(qGrid[key]);
          ctx.fillRect(x * CELL + 1, y * CELL + 1, CELL - 1, CELL - 1);
        } else if (grid[y][x]) {
          ctx.fillStyle = COLOR_ALIVE;
          ctx.fillRect(x * CELL + 1, y * CELL + 1, CELL - 1, CELL - 1);
        }
      }
    }

    // Entanglement borders (drawn over cell fill, under grid lines)
    for (const [key, ent] of Object.entries(entangledCells)) {
      const [x, y] = key.split(',').map(Number);
      ctx.strokeStyle = ent.mode === 'correlated' ? COLOR_ENT_CORR : COLOR_ENT_ANTI;
      ctx.lineWidth = 1.5;
      ctx.strokeRect(x * CELL + 1.5, y * CELL + 1.5, CELL - 3, CELL - 3);
    }

    drawGridLines();
  }

  function drawGridLines() {
    ctx.strokeStyle = COLOR_GRID;
    ctx.lineWidth = 0.5;
    ctx.beginPath();
    for (let x = 0; x <= gridWidth; x++) {
      ctx.moveTo(x * CELL, 0);
      ctx.lineTo(x * CELL, canvas.height);
    }
    for (let y = 0; y <= gridHeight; y++) {
      ctx.moveTo(0, y * CELL);
      ctx.lineTo(canvas.width, y * CELL);
    }
    ctx.stroke();
  }

  function renderCell(x, y) {
    if (x < 0 || x >= gridWidth || y < 0 || y >= gridHeight) return;
    const key = `${x},${y}`;

    // Fill
    if (qGrid[key] !== undefined) {
      ctx.fillStyle = superposedColor(qGrid[key]);
    } else {
      ctx.fillStyle = grid[y][x] ? COLOR_ALIVE : COLOR_DEAD;
    }
    ctx.fillRect(x * CELL + 1, y * CELL + 1, CELL - 1, CELL - 1);

    // Entanglement border
    const ent = entangledCells[key];
    if (ent) {
      ctx.strokeStyle = ent.mode === 'correlated' ? COLOR_ENT_CORR : COLOR_ENT_ANTI;
      ctx.lineWidth = 1.5;
      ctx.strokeRect(x * CELL + 1.5, y * CELL + 1.5, CELL - 3, CELL - 3);
    }

    // Outer grid line
    ctx.strokeStyle = COLOR_GRID;
    ctx.lineWidth = 0.5;
    ctx.strokeRect(x * CELL, y * CELL, CELL, CELL);
  }

  // ---- WebSocket ----
  const wsStatus = document.getElementById('ws-status');
  let ws = null;

  function connect() {
    const url = `ws://${location.host}/ws`;
    ws = new WebSocket(url);

    ws.onopen = () => {
      wsStatus.textContent = 'connected';
      wsStatus.className = 'connected';
    };

    ws.onclose = () => {
      wsStatus.textContent = 'disconnected — reconnecting…';
      wsStatus.className = 'error';
      setTimeout(connect, 2000);
    };

    ws.onerror = () => {
      wsStatus.textContent = 'connection error';
      wsStatus.className = 'error';
    };

    ws.onmessage = (ev) => handleServerMessage(JSON.parse(ev.data));
  }

  function send(obj) {
    if (ws && ws.readyState === WebSocket.OPEN) {
      ws.send(JSON.stringify(obj));
    }
  }

  function handleServerMessage(msg) {
    switch (msg.type) {
      case 'full_state': {
        if (msg.width && msg.height) {
          gridWidth = msg.width;
          gridHeight = msg.height;
          resizeCanvas();
        }
        initGrid();
        for (const [x, y] of msg.cells) {
          if (y < gridHeight && x < gridWidth) grid[y][x] = 1;
        }
        qGrid = {};
        for (const [x, y, amp] of (msg.superposed || [])) {
          qGrid[`${x},${y}`] = amp;
        }
        entangledCells = {};
        for (const [x1, y1, x2, y2, mode] of (msg.entangled || [])) {
          entangledCells[`${x1},${y1}`] = { partner: `${x2},${y2}`, mode };
          entangledCells[`${x2},${y2}`] = { partner: `${x1},${y1}`, mode };
        }
        renderFull();
        updateGenDisplay(msg.gen);
        break;
      }

      case 'changes': {
        // Apply classical state changes
        for (const [x, y, alive] of msg.cells) {
          grid[y][x] = alive ? 1 : 0;
        }
        // Apply quantum amplitude changes
        for (const [x, y, amp] of (msg.q_changes || [])) {
          const key = `${x},${y}`;
          if (amp === null) delete qGrid[key];
          else qGrid[key] = amp;
        }
        // Re-render all affected cells
        const dirty = new Set();
        for (const [x, y] of msg.cells)           dirty.add(`${x},${y}`);
        for (const [x, y] of (msg.q_changes || [])) dirty.add(`${x},${y}`);
        for (const key of dirty) {
          const [x, y] = key.split(',').map(Number);
          renderCell(x, y);
        }
        updateGenDisplay(msg.gen);
        if (msg.stats) applyStats(msg.stats);
        break;
      }

      case 'status': {
        if (msg.width && msg.height && (msg.width !== gridWidth || msg.height !== gridHeight)) {
          gridWidth = msg.width;
          gridHeight = msg.height;
          resizeCanvas();
          initGrid();
          renderFull();
        }
        applyStatus(msg);
        if (msg.quantum) applyQuantumStatus(msg.quantum);
        break;
      }

      case 'stats': {
        if (msg.stats) applyStats(msg.stats);
        break;
      }

      case 'seed_saved':
      case 'sweep_started':
      case 'sweep_plan':
      case 'sweep_progress':
      case 'sweep_done':
      case 'sweep_error': {
        handleSweepMessage(msg);
        break;
      }

      case 'seed_load_error': {
        rvNote.textContent = `Load failed: ${msg.message}`;
        rvNote.className = 'rv-note warn';
        console.error('seed_load_error:', msg.message);
        break;
      }
    }
  }

  // ---- UI state ----
  const btnPlay    = document.getElementById('btn-play');
  const btnStep    = document.getElementById('btn-step');
  const btnClear   = document.getElementById('btn-clear');
  const speedInput = document.getElementById('speed-input');
  const genDisplay = document.getElementById('gen-display');
  const statusDot  = document.getElementById('status-dot');

  function updateGenDisplay(gen) {
    genDisplay.textContent = `gen ${gen.toLocaleString()}`;
  }

  function applyStatus(msg) {
    updateGenDisplay(msg.gen);
    if (msg.running) {
      isRunning = true;
      btnPlay.textContent = 'Pause';
      btnPlay.classList.remove('paused');
      statusDot.classList.add('running');
    } else {
      isRunning = false;
      btnPlay.textContent = 'Play';
      btnPlay.classList.add('paused');
      statusDot.classList.remove('running');
    }
    if (document.activeElement !== speedInput) {
      speedInput.value = msg.speed;
    }
  }

  let isRunning = false;

  btnPlay.addEventListener('click', () => {
    isRunning = !isRunning;
    send({ type: isRunning ? 'play' : 'pause' });
  });

  btnStep.addEventListener('click', () => send({ type: 'step' }));

  btnClear.addEventListener('click', () => {
    isRunning = false;
    qGrid = {};
    entangledCells = {};
    entanglePending = null;
    send({ type: 'clear' });
  });

  speedInput.addEventListener('change', () => {
    const v = parseFloat(speedInput.value);
    if (!isNaN(v) && v > 0) send({ type: 'set_speed', value: v });
  });

  document.addEventListener('keydown', (e) => {
    if (e.code === 'Space' && e.target === document.body) {
      e.preventDefault();
      isRunning = !isRunning;
      send({ type: isRunning ? 'play' : 'pause' });
    }
  });

  // ---- Quantum parameter sliders ----
  function setupParamSlider(inputId, valId, paramKey, digits) {
    const input = document.getElementById(inputId);
    const val   = document.getElementById(valId);
    input.addEventListener('input', () => {
      const v = parseFloat(input.value);
      val.textContent = v.toFixed(digits);
      send({ type: 'set_quantum_params', params: { [paramKey]: v } });
    });
    return input;
  }

  const paramInputs = {
    quantum_strength:     setupParamSlider('p-quantum-strength',  'v-quantum-strength',  'quantum_strength',     2),
    collapse_prob:        setupParamSlider('p-collapse-prob',      'v-collapse-prob',      'collapse_prob',        2),
    tunneling_prob:       setupParamSlider('p-tunneling-prob',     'v-tunneling-prob',     'tunneling_prob',       3),
    tunneling_decay:      setupParamSlider('p-tunneling-decay',    'v-tunneling-decay',    'tunneling_decay',      1),
    entanglement_strength:setupParamSlider('p-entangle-strength',  'v-entangle-strength',  'entanglement_strength',2),
  };

  function applyQuantumStatus(q) {
    const update = (key, digits) => {
      const input = paramInputs[key];
      const val   = document.getElementById(`v-${key.replace(/_/g,'-')}`);
      if (input && document.activeElement !== input) {
        input.value = q[key];
        if (val) val.textContent = parseFloat(q[key]).toFixed(digits);
      }
    };
    update('quantum_strength',      2);
    update('collapse_prob',         2);
    update('tunneling_prob',        3);
    update('tunneling_decay',       1);
    update('entanglement_strength', 2);
  }

  // ---- Tool selection ----
  let currentTool = 'draw';
  const toolPanels = {
    superpose: document.getElementById('superpose-controls'),
    entangle:  document.getElementById('entangle-controls'),
  };

  document.getElementById('btn-tool-draw').addEventListener('click',      () => selectTool('draw'));
  document.getElementById('btn-tool-superpose').addEventListener('click', () => selectTool('superpose'));
  document.getElementById('btn-tool-entangle').addEventListener('click',  () => selectTool('entangle'));

  function selectTool(tool) {
    currentTool = tool;
    for (const btn of document.querySelectorAll('.tool-btn')) {
      btn.classList.toggle('active', btn.id === `btn-tool-${tool}`);
    }
    for (const [name, panel] of Object.entries(toolPanels)) {
      panel.classList.toggle('hidden', name !== tool);
    }
    if (tool !== 'entangle') {
      entanglePending = null;
      document.getElementById('entangle-status').textContent = 'click first cell';
    }
    canvas.style.cursor = tool === 'entangle' ? 'pointer' : 'crosshair';
  }

  // Superpose tool: amplitude slider
  const amplitudeInput   = document.getElementById('amplitude-input');
  const amplitudeDisplay = document.getElementById('amplitude-display');
  let superposAmplitude = 0.5;
  amplitudeInput.addEventListener('input', () => {
    superposAmplitude = parseFloat(amplitudeInput.value);
    amplitudeDisplay.textContent = superposAmplitude.toFixed(2);
  });

  // Entangle tool: mode toggle
  const btnEntangleMode  = document.getElementById('btn-entangle-mode');
  const entangleStatusEl = document.getElementById('entangle-status');
  let entangleMode = 'correlated';
  btnEntangleMode.addEventListener('click', () => {
    entangleMode = entangleMode === 'correlated' ? 'anti-correlated' : 'correlated';
    btnEntangleMode.textContent = entangleMode === 'correlated' ? 'Correlated' : 'Anti-correlated';
    btnEntangleMode.dataset.mode = entangleMode;
  });

  // ---- Drawing / painting ----
  let painting = false;
  let paintState = null;
  let pendingCells = [];
  let lastPaintedCell = null;
  let entanglePending = null; // {x, y} | null

  function cellFromEvent(e) {
    const rect   = canvas.getBoundingClientRect();
    const scaleX = canvas.width  / rect.width;
    const scaleY = canvas.height / rect.height;
    const cx = Math.floor(((e.clientX - rect.left) * scaleX) / CELL);
    const cy = Math.floor(((e.clientY - rect.top)  * scaleY) / CELL);
    return [cx, cy];
  }

  // --- Draw tool ---
  function paintCell(x, y) {
    if (x < 0 || x >= gridWidth || y < 0 || y >= gridHeight) return;
    const key = `${x},${y}`;
    if (lastPaintedCell === key) return;
    lastPaintedCell = key;
    grid[y][x] = paintState ? 1 : 0;
    delete qGrid[key]; // drawing over a superposed cell collapses it
    renderCell(x, y);
    pendingCells.push([x, y, paintState]);
  }

  function flushDraw() {
    if (pendingCells.length > 0) {
      send({ type: 'draw', cells: pendingCells });
      pendingCells = [];
    }
    painting = false;
    lastPaintedCell = null;
  }

  // --- Superpose tool ---
  function paintCellSuperpose(x, y) {
    if (x < 0 || x >= gridWidth || y < 0 || y >= gridHeight) return;
    const key = `${x},${y}`;
    if (lastPaintedCell === key) return;
    lastPaintedCell = key;
    if (paintState) {
      qGrid[key] = superposAmplitude;
    } else {
      delete qGrid[key];
    }
    renderCell(x, y);
    pendingCells.push([x, y, paintState ? superposAmplitude : 0]);
  }

  function flushSuperpose() {
    if (pendingCells.length > 0) {
      send({ type: 'set_superposition', cells: pendingCells });
      pendingCells = [];
    }
    painting = false;
    lastPaintedCell = null;
  }

  // --- Entangle tool ---
  function handleEntangleClick(e, x, y) {
    if (e.button === 2) {
      // Right-click: disentangle
      const key = `${x},${y}`;
      if (entangledCells[key]) {
        const partnerKey = entangledCells[key].partner;
        const [px, py] = partnerKey.split(',').map(Number);
        delete entangledCells[key];
        delete entangledCells[partnerKey];
        send({ type: 'disentangle', x, y });
        renderCell(x, y);
        renderCell(px, py);
      }
      return;
    }

    if (entanglePending === null) {
      entanglePending = { x, y };
      // Draw pending highlight
      ctx.strokeStyle = '#fbbf24';
      ctx.lineWidth = 2;
      ctx.strokeRect(x * CELL + 1.5, y * CELL + 1.5, CELL - 3, CELL - 3);
      entangleStatusEl.textContent = `(${x},${y}) → click second cell`;
    } else {
      const { x: x1, y: y1 } = entanglePending;
      entanglePending = null;
      entangleStatusEl.textContent = 'click first cell';
      if (x === x1 && y === y1) {
        renderCell(x1, y1); // clear the highlight
        return;
      }
      // Optimistic local update
      const k1 = `${x1},${y1}`, k2 = `${x},${y}`;
      entangledCells[k1] = { partner: k2, mode: entangleMode };
      entangledCells[k2] = { partner: k1, mode: entangleMode };
      send({ type: 'entangle', x1, y1, x2: x, y2: y, mode: entangleMode });
      renderCell(x1, y1);
      renderCell(x, y);
    }
  }

  // ---- Canvas event routing ----
  canvas.addEventListener('mousedown', (e) => {
    const [x, y] = cellFromEvent(e);

    if (currentTool === 'entangle') {
      handleEntangleClick(e, x, y);
      return;
    }

    painting = true;
    lastPaintedCell = null;

    if (currentTool === 'draw') {
      paintState = grid[y] !== undefined && grid[y][x] === 0;
      paintCell(x, y);
    } else if (currentTool === 'superpose') {
      paintState = e.button !== 2;
      paintCellSuperpose(x, y);
    }
  });

  canvas.addEventListener('mousemove', (e) => {
    if (!painting) return;
    const [x, y] = cellFromEvent(e);
    if (currentTool === 'draw')      paintCell(x, y);
    else if (currentTool === 'superpose') paintCellSuperpose(x, y);
  });

  function flushPaint() {
    if (!painting) return;
    if (currentTool === 'draw')      flushDraw();
    else if (currentTool === 'superpose') flushSuperpose();
    painting = false;
    lastPaintedCell = null;
  }

  canvas.addEventListener('mouseup',    flushPaint);
  canvas.addEventListener('mouseleave', flushPaint);
  canvas.addEventListener('contextmenu', (e) => e.preventDefault());

  // ---- Statistics ----
  const SPARKS = {
    pop: { canvas: document.getElementById('spark-pop'), cur: document.getElementById('spark-pop-cur'), key: 'population',          color: '#34d399' },
    exp: { canvas: document.getElementById('spark-exp'), cur: document.getElementById('spark-exp-cur'), key: 'expected_population', color: '#a5b4fc' },
    act: { canvas: document.getElementById('spark-act'), cur: document.getElementById('spark-act-cur'), key: 'activity',            color: '#fbbf24' },
    sup: { canvas: document.getElementById('spark-sup'), cur: document.getElementById('spark-sup-cur'), key: 'superposed',          color: '#c084fc' },
  };

  function sizeSparkCanvas(c) {
    const dpr = window.devicePixelRatio || 1;
    const w = c.clientWidth, h = c.clientHeight;
    if (c.width !== w * dpr || c.height !== h * dpr) {
      c.width = w * dpr;
      c.height = h * dpr;
      const x = c.getContext('2d');
      x.setTransform(dpr, 0, 0, dpr, 0, 0);
    }
  }

  function drawSparkline(c, data, color) {
    sizeSparkCanvas(c);
    const x = c.getContext('2d');
    const w = c.clientWidth, h = c.clientHeight;
    x.clearRect(0, 0, w, h);
    if (!data || data.length === 0) return;

    const lo = Math.min(...data);
    const hi = Math.max(...data);
    const range = (hi - lo) || 1;
    const n = data.length;

    // Filled area
    x.beginPath();
    x.moveTo(0, h);
    for (let i = 0; i < n; i++) {
      const xp = (i / (n - 1 || 1)) * w;
      const yp = h - ((data[i] - lo) / range) * (h - 2) - 1;
      x.lineTo(xp, yp);
    }
    x.lineTo(w, h);
    x.closePath();
    x.fillStyle = color + '22';
    x.fill();

    // Line
    x.beginPath();
    for (let i = 0; i < n; i++) {
      const xp = (i / (n - 1 || 1)) * w;
      const yp = h - ((data[i] - lo) / range) * (h - 2) - 1;
      if (i === 0) x.moveTo(xp, yp);
      else x.lineTo(xp, yp);
    }
    x.strokeStyle = color;
    x.lineWidth = 1;
    x.stroke();
  }

  const PHASE_CLASSES = ['extinct', 'stable', 'growing', 'shrinking', 'oscillating', 'active'];

  function applyStats(s) {
    // Phase
    const phasePill = document.getElementById('s-phase');
    const phaseTxt = (s.phase || '—').toLowerCase();
    phasePill.textContent = s.phase || '—';
    for (const cls of PHASE_CLASSES) phasePill.classList.remove(cls);
    if (phaseTxt.startsWith('oscillating')) phasePill.classList.add('oscillating');
    else if (PHASE_CLASSES.includes(phaseTxt)) phasePill.classList.add(phaseTxt);

    document.getElementById('s-period').textContent = s.period > 0 ? s.period : '—';
    document.getElementById('s-steady').textContent = s.steady_generations;

    // Population
    document.getElementById('s-pop').textContent = s.population.toLocaleString();
    document.getElementById('s-density').textContent = (s.density * 100).toFixed(2) + '%';
    document.getElementById('s-expected').textContent = s.expected_population.toFixed(2);
    document.getElementById('s-peak-pop').textContent = s.peak_population.toLocaleString();
    document.getElementById('s-peak-expected').textContent = s.peak_expected_population.toFixed(2);

    // This step
    document.getElementById('s-births').textContent = s.births;
    document.getElementById('s-deaths').textContent = s.deaths;
    document.getElementById('s-activity').textContent = s.activity;
    document.getElementById('s-collapses').textContent = s.collapses;
    document.getElementById('s-tunnel').textContent = `${s.tunnel_in} / ${s.tunnel_out}`;
    document.getElementById('s-ent-fires').textContent = s.entanglement_fires;

    // Quantum state
    document.getElementById('s-superposed').textContent = s.superposed.toLocaleString();
    document.getElementById('s-mean-amp').textContent = s.mean_amplitude.toFixed(3);
    document.getElementById('s-amp-entropy').textContent = s.amplitude_entropy_bits.toFixed(2) + ' bits';
    document.getElementById('s-ent-pairs').textContent = s.entangled_pairs;
    document.getElementById('s-peak-superposed').textContent = s.peak_superposed.toLocaleString();

    // Spatial
    document.getElementById('s-components').textContent = s.components;
    document.getElementById('s-largest').textContent = s.largest_component;
    document.getElementById('s-center').textContent =
      (s.population > 0) ? `(${s.center_x.toFixed(1)}, ${s.center_y.toFixed(1)})` : '—';
    document.getElementById('s-spread').textContent = s.spread.toFixed(2);

    // Cumulative
    document.getElementById('s-tot-births').textContent = s.total_births.toLocaleString();
    document.getElementById('s-tot-deaths').textContent = s.total_deaths.toLocaleString();
    document.getElementById('s-tot-collapses').textContent = s.total_collapses.toLocaleString();
    document.getElementById('s-tot-tunnel').textContent =
      `${s.total_tunnel_in.toLocaleString()} / ${s.total_tunnel_out.toLocaleString()}`;
    document.getElementById('s-tot-ent').textContent = s.total_entanglement_fires.toLocaleString();

    // Sparklines
    if (s.history) {
      for (const spark of Object.values(SPARKS)) {
        const data = s.history[spark.key] || [];
        drawSparkline(spark.canvas, data, spark.color);
        const last = data.length ? data[data.length - 1] : 0;
        spark.cur.textContent = (typeof last === 'number' && !Number.isInteger(last))
          ? last.toFixed(2)
          : last.toLocaleString();
      }
    }
  }

  window.addEventListener('resize', () => {
    // Re-render sparklines on resize so they scale to new width
    for (const spark of Object.values(SPARKS)) {
      sizeSparkCanvas(spark.canvas);
    }
  });

  // ===================================================================
  // Results viewer — heatmap of a metric over two swept parameter axes
  // ===================================================================
  const RV_PARAMS = ['tunneling_prob', 'tunneling_decay', 'collapse_prob',
                     'entanglement_strength', 'quantum_strength'];
  const VIRIDIS = [[68, 1, 84], [59, 82, 139], [33, 145, 140], [94, 201, 98], [253, 231, 37]];
  const RV_CATS = ['#60a5fa', '#34d399', '#fbbf24', '#f87171', '#c084fc',
                   '#22d3ee', '#fb923c', '#a3e635', '#f472b6', '#94a3b8'];

  const rvFileSel   = document.getElementById('rv-file');
  const rvMetricSel = document.getElementById('rv-metric');
  const rvXSel      = document.getElementById('rv-x');
  const rvYSel      = document.getElementById('rv-y');
  const rvAggSel    = document.getElementById('rv-agg');
  const rvRefresh   = document.getElementById('rv-refresh');
  const rvNote      = document.getElementById('rv-note');
  const rvCanvas    = document.getElementById('rv-canvas');
  const rvTooltip   = document.getElementById('rv-tooltip');
  const rvLegend    = document.getElementById('rv-legend');

  let rvState = null;   // {header, rows, sweptParams, axisVals, metrics}
  let rvCells = null;   // last-rendered layout for tooltip hit-testing
  let rvLoadedOnce = false;

  function viridis(t) {
    t = Math.max(0, Math.min(1, t));
    const s = t * (VIRIDIS.length - 1);
    const i = Math.floor(s), f = s - i;
    const a = VIRIDIS[i], b = VIRIDIS[Math.min(i + 1, VIRIDIS.length - 1)];
    return `rgb(${Math.round(a[0] + (b[0] - a[0]) * f)},` +
           `${Math.round(a[1] + (b[1] - a[1]) * f)},` +
           `${Math.round(a[2] + (b[2] - a[2]) * f)})`;
  }

  function rvFmt(v) {
    if (v === null || v === undefined || v === '') return '–';
    if (typeof v !== 'number') return String(v);
    if (Number.isInteger(v)) return String(v);
    const a = Math.abs(v);
    if (a >= 100) return v.toFixed(0);
    if (a >= 1) return String(+v.toFixed(2));
    return String(+v.toPrecision(2));
  }

  function rvParseCSV(text) {
    const lines = text.trim().split(/\r?\n/);
    if (lines.length < 2) return { header: [], rows: [] };
    const header = lines[0].split(',');
    const rows = [];
    for (let i = 1; i < lines.length; i++) {
      if (!lines[i]) continue;
      const cells = lines[i].split(',');
      const obj = {};
      for (let j = 0; j < header.length; j++) {
        const v = cells[j];
        if (v === undefined || v === '') { obj[header[j]] = null; continue; }
        const n = Number(v);
        obj[header[j]] = (Number.isNaN(n) || v.trim() === '') ? v : n;
      }
      rows.push(obj);
    }
    return { header, rows };
  }

  function rvAnalyze(header, rows) {
    const sweptParams = [];
    const axisVals = {};
    for (const p of RV_PARAMS) {
      const idxCol = 'idx_' + p, pCol = 'p_' + p;
      if (!header.includes(idxCol)) continue;
      const m = new Map();
      for (const r of rows) {
        const idx = r[idxCol];
        if (idx === null || idx === undefined || idx === '') continue;
        if (!m.has(idx)) m.set(idx, r[pCol]);
      }
      if (m.size >= 2) { sweptParams.push(p); axisVals[p] = m; }
    }
    const skip = new Set(['seed_name', 'config_index']);
    const metrics = {};
    for (const c of header) {
      if (skip.has(c) || c.startsWith('p_') || c.startsWith('idx_')) continue;
      let numeric = true, anyVal = false;
      for (const r of rows) {
        const v = r[c];
        if (v === null || v === undefined || v === '') continue;
        anyVal = true;
        if (typeof v !== 'number') { numeric = false; break; }
      }
      if (anyVal) metrics[c] = numeric ? 'numeric' : 'categorical';
    }
    return { sweptParams, axisVals, metrics };
  }

  function rvAgg(vals, mode) {
    if (mode === 'max') return Math.max(...vals);
    if (mode === 'min') return Math.min(...vals);
    if (mode === 'median') {
      const s = [...vals].sort((a, b) => a - b), m = s.length >> 1;
      return s.length % 2 ? s[m] : (s[m - 1] + s[m]) / 2;
    }
    return vals.reduce((a, b) => a + b, 0) / vals.length; // mean
  }

  function rvMode(arr) {
    const c = new Map();
    let best = null, bc = -1;
    for (const v of arr) {
      const n = (c.get(v) || 0) + 1;
      c.set(v, n);
      if (n > bc) { bc = n; best = v; }
    }
    return best;
  }

  function rvNormPhase(metric, v) {
    // Collapse "oscillating (p=7)" -> "oscillating" so phase colours stay to 6.
    return (metric === 'phase' && typeof v === 'string') ? v.split(' (')[0] : v;
  }

  async function rvFetchFiles(selectNewest) {
    try {
      const data = await (await fetch('/api/results')).json();
      const files = data.files || [];
      const prev = rvFileSel.value;
      rvFileSel.innerHTML = files.length
        ? files.map(f => `<option value="${f.name}">${f.name}</option>`).join('')
        : '<option value="">— no results yet —</option>';
      if (!files.length) { rvState = null; rvCells = null; rvNote.textContent = 'no result files in results/'; return; }
      if (selectNewest) { rvFileSel.value = files[0].name; await rvLoad(files[0].name); }
      else if (prev && files.some(f => f.name === prev)) { rvFileSel.value = prev; }
      else { rvFileSel.value = files[0].name; await rvLoad(files[0].name); }
    } catch (e) {
      rvNote.textContent = 'could not list results';
    }
  }

  async function rvLoad(name) {
    if (!name) return;
    rvNote.textContent = 'loading…';
    try {
      const text = await (await fetch('/api/results/' + encodeURIComponent(name))).text();
      const { header, rows } = rvParseCSV(text);
      const { sweptParams, axisVals, metrics } = rvAnalyze(header, rows);
      rvState = { header, rows, sweptParams, axisVals, metrics };

      const metricNames = Object.keys(metrics);
      rvMetricSel.innerHTML = metricNames
        .map(m => `<option value="${m}">${m}${metrics[m] === 'categorical' ? ' (cat)' : ''}</option>`)
        .join('');
      if (metricNames.includes('population')) rvMetricSel.value = 'population';

      rvXSel.innerHTML = sweptParams.length
        ? sweptParams.map(p => `<option value="${p}">${p}</option>`).join('')
        : '<option value="">(none)</option>';
      rvYSel.innerHTML = '<option value="">(none)</option>' +
        sweptParams.map(p => `<option value="${p}">${p}</option>`).join('');
      if (sweptParams.length >= 1) rvXSel.value = sweptParams[0];
      rvYSel.value = sweptParams.length >= 2 ? sweptParams[1] : '';

      rvUpdateNote();
      rvDraw();
    } catch (e) {
      rvNote.textContent = 'failed to load ' + name;
      console.error(e);
    }
  }

  function rvUpdateNote() {
    if (!rvState) return;
    const xP = rvXSel.value;
    const yP = (rvYSel.value && rvYSel.value !== xP) ? rvYSel.value : '';
    const others = rvState.sweptParams.filter(p => p !== xP && p !== yP);
    let s = `${rvState.rows.length.toLocaleString()} configs · swept: ${rvState.sweptParams.join(', ') || 'none'}`;
    rvNote.className = 'rv-note';
    if (others.length) {
      s += ` · ${rvAggSel.value} over ${others.join(', ')}`;
      rvNote.className = 'rv-note warn';
    }
    rvNote.textContent = s;
  }

  function rvDraw() {
    const ctx = rvCanvas.getContext('2d');
    if (!rvState || !rvMetricSel.value || !rvXSel.value) {
      rvCells = null;
      rvCanvas.width = 1; rvCanvas.height = 1;
      rvLegend.innerHTML = '';
      return;
    }
    const metric = rvMetricSel.value;
    const xP = rvXSel.value;
    const yP = (rvYSel.value && rvYSel.value !== xP) ? rvYSel.value : '';
    const agg = rvAggSel.value;
    const mtype = rvState.metrics[metric];

    const xs = [...rvState.axisVals[xP].keys()].sort((a, b) => a - b);
    const ys = yP ? [...rvState.axisVals[yP].keys()].sort((a, b) => a - b) : [null];
    const nx = xs.length, ny = ys.length;
    const xIndex = new Map(xs.map((v, i) => [v, i]));
    const yIndex = yP ? new Map(ys.map((v, i) => [v, i])) : new Map([[null, 0]]);

    const buckets = new Map();
    for (const r of rvState.rows) {
      const ix = xIndex.get(r['idx_' + xP]);
      const iy = yP ? yIndex.get(r['idx_' + yP]) : 0;
      if (ix === undefined || iy === undefined) continue;
      let v = r[metric];
      if (v === null || v === undefined || v === '') continue;
      v = rvNormPhase(metric, v);
      const k = ix + '|' + iy;
      if (!buckets.has(k)) buckets.set(k, []);
      buckets.get(k).push(v);
    }

    const cellVal = new Map(), cellCount = new Map();
    for (const [k, arr] of buckets) {
      cellCount.set(k, arr.length);
      cellVal.set(k, mtype === 'numeric' ? rvAgg(arr, agg) : rvMode(arr));
    }

    let vmin = Infinity, vmax = -Infinity, cats = [];
    if (mtype === 'numeric') {
      for (const v of cellVal.values()) { if (v < vmin) vmin = v; if (v > vmax) vmax = v; }
      if (!isFinite(vmin)) { vmin = 0; vmax = 1; }
      if (vmin === vmax) vmax = vmin + 1;
    } else {
      cats = [...new Set(cellVal.values())].sort();
    }
    const catColor = new Map(cats.map((c, i) => [c, RV_CATS[i % RV_CATS.length]]));

    const L = 64, Tm = 14, R = 14, B = 54, plotMax = 600;
    const cw = Math.max(4, Math.min(42, Math.floor(plotMax / nx)));
    const ch = Math.max(4, Math.min(42, Math.floor(plotMax / ny)));
    const cssW = L + nx * cw + R, cssH = Tm + ny * ch + B;
    const dpr = window.devicePixelRatio || 1;
    rvCanvas.width = cssW * dpr; rvCanvas.height = cssH * dpr;
    rvCanvas.style.width = cssW + 'px'; rvCanvas.style.height = cssH + 'px';
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, cssW, cssH);

    for (let ix = 0; ix < nx; ix++) {
      for (let iy = 0; iy < ny; iy++) {
        const k = ix + '|' + iy;
        const px = L + ix * cw, py = Tm + (ny - 1 - iy) * ch;
        if (!cellVal.has(k)) { ctx.fillStyle = '#0b1220'; ctx.fillRect(px, py, cw, ch); continue; }
        const v = cellVal.get(k);
        ctx.fillStyle = mtype === 'numeric' ? viridis((v - vmin) / (vmax - vmin)) : catColor.get(v);
        ctx.fillRect(px, py, cw, ch);
      }
    }

    if (cw >= 10 && ch >= 10) {
      ctx.strokeStyle = 'rgba(15,23,42,0.6)'; ctx.lineWidth = 1;
      for (let ix = 0; ix <= nx; ix++) {
        ctx.beginPath(); ctx.moveTo(L + ix * cw, Tm); ctx.lineTo(L + ix * cw, Tm + ny * ch); ctx.stroke();
      }
      for (let iy = 0; iy <= ny; iy++) {
        ctx.beginPath(); ctx.moveTo(L, Tm + iy * ch); ctx.lineTo(L + nx * cw, Tm + iy * ch); ctx.stroke();
      }
    }

    ctx.fillStyle = '#9ca3af'; ctx.font = '9px ui-monospace, monospace';
    ctx.textAlign = 'center'; ctx.textBaseline = 'top';
    const xEvery = Math.max(1, Math.ceil(nx / 10));
    for (let ix = 0; ix < nx; ix += xEvery) {
      ctx.fillText(rvFmt(rvState.axisVals[xP].get(xs[ix])), L + ix * cw + cw / 2, Tm + ny * ch + 4);
    }
    if (yP) {
      ctx.textAlign = 'right'; ctx.textBaseline = 'middle';
      const yEvery = Math.max(1, Math.ceil(ny / 12));
      for (let iy = 0; iy < ny; iy += yEvery) {
        ctx.fillText(rvFmt(rvState.axisVals[yP].get(ys[iy])), L - 5, Tm + (ny - 1 - iy) * ch + ch / 2);
      }
    }

    ctx.fillStyle = '#cbd5e1'; ctx.font = '10px ui-monospace, monospace';
    ctx.textAlign = 'center'; ctx.textBaseline = 'bottom';
    ctx.fillText(xP, L + nx * cw / 2, cssH - 4);
    if (yP) {
      ctx.save();
      ctx.translate(12, Tm + ny * ch / 2);
      ctx.rotate(-Math.PI / 2);
      ctx.textAlign = 'center'; ctx.textBaseline = 'top';
      ctx.fillText(yP, 0, 0);
      ctx.restore();
    }

    if (mtype === 'numeric') {
      rvLegend.innerHTML =
        `<span>${rvFmt(vmin)}</span>` +
        `<span class="rv-legend-grad" style="background:linear-gradient(90deg,` +
        `rgb(68,1,84),rgb(59,82,139),rgb(33,145,140),rgb(94,201,98),rgb(253,231,37))"></span>` +
        `<span>${rvFmt(vmax)}</span>`;
    } else {
      rvLegend.innerHTML = '<div class="rv-legend-cats">' +
        cats.map(c => `<span class="rv-cat"><span class="sw" style="background:${catColor.get(c)}"></span>${c}</span>`).join('') +
        '</div>';
    }

    rvCells = { L, Tm, cw, ch, nx, ny, xs, ys, xP, yP, metric, cellVal, cellCount };
  }

  rvCanvas.addEventListener('mousemove', (e) => {
    if (!rvCells) { rvTooltip.classList.add('hidden'); return; }
    const rect = rvCanvas.getBoundingClientRect();
    const mx = e.clientX - rect.left, my = e.clientY - rect.top;
    const { L, Tm, cw, ch, nx, ny, xs, ys, xP, yP, metric, cellVal, cellCount } = rvCells;
    const ix = Math.floor((mx - L) / cw);
    const row = Math.floor((my - Tm) / ch);
    const iy = ny - 1 - row;
    if (ix < 0 || ix >= nx || row < 0 || row >= ny) { rvTooltip.classList.add('hidden'); return; }
    const k = ix + '|' + iy;
    if (!cellVal.has(k)) { rvTooltip.classList.add('hidden'); return; }
    const xval = rvState.axisVals[xP].get(xs[ix]);
    const yval = yP ? rvState.axisVals[yP].get(ys[iy]) : null;
    const val = cellVal.get(k), n = cellCount.get(k);
    rvTooltip.innerHTML =
      `${xP}=${rvFmt(xval)}${yP ? `<br>${yP}=${rvFmt(yval)}` : ''}` +
      `<br><span class="tt-metric">${metric}=${rvFmt(val)}</span>${n > 1 ? ` (n=${n})` : ''}`;
    rvTooltip.style.left = (L + ix * cw + cw / 2) + 'px';
    rvTooltip.style.top = (Tm + row * ch) + 'px';
    rvTooltip.classList.remove('hidden');
  });
  rvCanvas.addEventListener('mouseleave', () => rvTooltip.classList.add('hidden'));

  rvCanvas.addEventListener('click', (e) => {
    const rect = rvCanvas.getBoundingClientRect();
    const mx = e.clientX - rect.left, my = e.clientY - rect.top;
    console.log('[rv-click] mx=', mx.toFixed(1), 'my=', my.toFixed(1),
                'rvCells=', !!rvCells, 'rvState=', !!rvState);
    if (!rvCells || !rvState) return;
    const { L, Tm, cw, ch, nx, ny, xs, ys, xP, yP, cellVal } = rvCells;
    const ix = Math.floor((mx - L) / cw);
    const row = Math.floor((my - Tm) / ch);
    const iy = ny - 1 - row;
    console.log('[rv-click] ix=', ix, 'row=', row, 'iy=', iy,
                'inBounds=', ix >= 0 && ix < nx && row >= 0 && row < ny,
                'hasCell=', cellVal.has(ix + '|' + iy));
    if (ix < 0 || ix >= nx || row < 0 || row >= ny) return;
    if (!cellVal.has(ix + '|' + iy)) return;

    // Find any CSV row that maps to this heatmap cell.
    const matchRow = rvState.rows.find(r => {
      if (r['idx_' + xP] !== xs[ix]) return false;
      if (yP && r['idx_' + yP] !== ys[iy]) return false;
      return true;
    });
    if (!matchRow) { console.warn('load_seed: no matching row for', ix, iy); return; }

    const seedName = matchRow.seed_name;
    if (!seedName || typeof seedName !== 'string') {
      console.warn('load_seed: row has no seed_name', matchRow);
      rvNote.textContent = 'Cannot load: CSV has no seed_name column';
      rvNote.className = 'rv-note warn';
      return;
    }

    const params = {
      tunneling_prob:        matchRow.p_tunneling_prob        ?? 0,
      tunneling_decay:       matchRow.p_tunneling_decay       ?? 1.5,
      collapse_prob:         matchRow.p_collapse_prob         ?? 0.05,
      entanglement_strength: matchRow.p_entanglement_strength ?? 1.0,
      quantum_strength:      matchRow.p_quantum_strength      ?? 1.0,
    };

    console.log('load_seed:', seedName, params);
    send({ type: 'load_seed', name: seedName, params });

    // Optimistic feedback in the note bar.
    const xv = rvFmt(rvState.axisVals[xP].get(xs[ix]));
    const yv = yP ? `, ${yP}=${rvFmt(rvState.axisVals[yP].get(ys[iy]))}` : '';
    rvNote.textContent = `Loading: ${xP}=${xv}${yv} — scroll up to watch`;
    rvNote.className = 'rv-note';

    // Scroll the board into view so the user can watch immediately.
    document.getElementById('canvas').scrollIntoView({ behavior: 'smooth', block: 'start' });
  });

  rvRefresh.addEventListener('click', () => rvFetchFiles(false));
  rvFileSel.addEventListener('change', () => rvLoad(rvFileSel.value));
  for (const el of [rvMetricSel, rvXSel, rvYSel, rvAggSel]) {
    el.addEventListener('change', () => { if (rvState) { rvUpdateNote(); rvDraw(); } });
  }
  document.getElementById('results-panel').addEventListener('toggle', (e) => {
    if (e.target.open && !rvLoadedOnce) { rvLoadedOnce = true; rvFetchFiles(false); }
  });

  // ---- Parameter sweep ----
  const btnRunSweep    = document.getElementById('btn-run-sweep');
  const btnCancelSweep = document.getElementById('btn-cancel-sweep');
  const sweepDivisions = document.getElementById('sweep-divisions');
  const sweepMaxGens   = document.getElementById('sweep-maxgens');
  const sweepNotes     = document.getElementById('sweep-notes');
  const sweepProgWrap  = document.getElementById('sweep-progress-wrap');
  const sweepBarFill   = document.getElementById('sweep-bar-fill');
  const sweepStatus    = document.getElementById('sweep-status');
  const btnResumeSweep = document.getElementById('btn-resume-sweep');
  const btnRefreshResume = document.getElementById('btn-refresh-resume');
  const resumeFileSel  = document.getElementById('resume-file');
  let sweepRunning = false;

  function fmtTime(s) {
    s = Math.max(0, Math.round(s));
    if (s < 60) return `${s}s`;
    const m = Math.floor(s / 60);
    if (m < 60) return `${m}m ${s % 60}s`;
    return `${Math.floor(m / 60)}h ${m % 60}m`;
  }

  function setSweepRunning(on) {
    sweepRunning = on;
    btnRunSweep.disabled = on;
    btnRunSweep.textContent = on ? 'Running…' : 'Run Sweep';
    btnResumeSweep.disabled = on;
    resumeFileSel.disabled = on;
    btnCancelSweep.classList.toggle('hidden', !on);
    if (on) sweepProgWrap.classList.remove('hidden');
  }

  async function populateResumeFiles() {
    try {
      const data = await (await fetch('/api/results')).json();
      const files = data.files || [];
      const prev = resumeFileSel.value;
      resumeFileSel.innerHTML = files.length
        ? '<option value="">— select a results file —</option>' +
          files.map(f => `<option value="${f.name}">${f.name}</option>`).join('')
        : '<option value="">— no results yet —</option>';
      if (prev && files.some(f => f.name === prev)) resumeFileSel.value = prev;
    } catch (e) {
      console.error('populateResumeFiles:', e);
    }
  }

  btnRunSweep.addEventListener('click', () => {
    if (sweepRunning) return;
    document.getElementById('experiment-panel').open = true;
    const divisions = Math.max(2, parseInt(sweepDivisions.value, 10) || 10);
    const maxGens   = Math.max(10, parseInt(sweepMaxGens.value, 10) || 10000);
    setSweepRunning(true);
    sweepStatus.className = '';
    sweepStatus.textContent = 'starting…';
    sweepBarFill.style.width = '0%';
    sweepNotes.textContent = '';
    // Pause the live sim locally too (server also pauses).
    isRunning = false;
    send({ type: 'run_sweep', divisions, max_gens: maxGens });
  });

  btnCancelSweep.addEventListener('click', () => {
    send({ type: 'cancel_sweep' });
    sweepStatus.textContent = 'cancelling…';
  });

  btnResumeSweep.addEventListener('click', () => {
    if (sweepRunning) return;
    const name = resumeFileSel.value;
    if (!name) {
      sweepProgWrap.classList.remove('hidden');
      sweepStatus.className = 'error';
      sweepStatus.textContent = 'pick a results CSV to resume';
      return;
    }
    document.getElementById('experiment-panel').open = true;
    setSweepRunning(true);
    sweepStatus.className = '';
    sweepStatus.textContent = `resuming ${name}…`;
    sweepBarFill.style.width = '0%';
    sweepNotes.textContent = '';
    isRunning = false; // server pauses the live sim; mirror locally
    send({ type: 'resume_sweep', name });
  });

  btnRefreshResume.addEventListener('click', () => populateResumeFiles());
  document.getElementById('experiment-panel').addEventListener('toggle', (e) => {
    if (e.target.open) populateResumeFiles();
  });
  populateResumeFiles();

  function handleSweepMessage(msg) {
    switch (msg.type) {
      case 'seed_saved':
        sweepStatus.className = '';
        sweepStatus.textContent =
          `seed saved: ${msg.cells} cells, ${msg.superposed} superposed, ${msg.entangled} entangled pairs`;
        break;

      case 'sweep_started':
        setSweepRunning(true);
        sweepStatus.textContent = `launched (${msg.divisions} divisions, ≤ ${msg.max_gens.toLocaleString()} gens)…`;
        break;

      case 'sweep_plan': {
        const axes = msg.axes || {};
        const axisStr = Object.keys(axes).length
          ? Object.entries(axes).map(([k, n]) => `${k}×${n}`).join(', ')
          : 'none (empty seed)';
        const parts = [`${msg.total.toLocaleString()} configs`, `axes: ${axisStr}`];
        if (msg.skipped) parts.push(`${msg.skipped} already done`);
        sweepNotes.innerHTML =
          parts.join(' · ') +
          (msg.notes && msg.notes.length ? '<br>' + msg.notes.join('<br>') : '');
        break;
      }

      case 'sweep_progress': {
        const frac = msg.total ? msg.done / msg.total : 0;
        sweepBarFill.style.width = `${(frac * 100).toFixed(1)}%`;
        sweepStatus.className = '';
        sweepStatus.textContent =
          `${msg.done.toLocaleString()} / ${msg.total.toLocaleString()} configs ` +
          `(${(frac * 100).toFixed(1)}%) · ${msg.rate}/s · ` +
          `elapsed ${fmtTime(msg.elapsed)} · eta ${fmtTime(msg.eta)}`;
        break;
      }

      case 'sweep_done':
        setSweepRunning(false);
        sweepBarFill.style.width = '100%';
        if (msg.error || msg.returncode) {
          sweepStatus.className = 'error';
          sweepStatus.textContent = `sweep failed (exit ${msg.returncode}). See server console.`;
        } else {
          sweepStatus.className = 'done';
          const where = msg.out ? msg.out.split(/[\\/]/).pop() : 'results/';
          const rows = (msg.rows != null) ? `${msg.rows.toLocaleString()} rows → ` : '';
          sweepStatus.textContent = `done in ${fmtTime(msg.elapsed || 0)} · ${rows}results/${where}`;
          // Surface the fresh results in the viewer automatically.
          document.getElementById('results-panel').open = true;
          rvLoadedOnce = true;
          rvFetchFiles(true);
          populateResumeFiles();
        }
        break;

      case 'sweep_error':
        sweepStatus.className = 'error';
        sweepStatus.textContent = msg.message || 'sweep error';
        if (/already running/.test(msg.message || '')) break;
        setSweepRunning(false);
        break;
    }
  }

  // ---- Init ----
  resizeCanvas();
  initGrid();
  renderFull();
  connect();
})();
