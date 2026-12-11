(() => {
  'use strict';

  const state = {
    activeView: 'realtime', // 'realtime' | 'cumulative'
    range: '1h',
    cumRange: '24h',
    vlan: 'all',
    search: '',
    cumSearch: '',
    activity: 'all',
    sortBy: 'total_bytes',
    sortDir: 'desc',
    cumSortBy: 'cum_total',
    cumSortDir: 'desc',
    cumChartMode: 'curves', // 'curves' | 'stacked' | 'top_assets'
    cumTopMetric: 'total',  // 'total' | 'down' | 'up'
    cumData: null,
    chartMode: 'mirrored', // 'mirrored' | 'overlay'
    liveEnabled: true,
    assets: [],
    vlans: [],
    mainTrace: null,
    selectedAssetId: null,
    drawerRange: '1h',
    drawerMode: 'rate', // 'rate' | 'cumulative'
    drawerTrace: null,
    pinnedIds: new Set(),
    compareMetric: 'down', // 'down' | 'up' | 'total'
    compareSeries: [],
    sse: null,
    refreshTimer: null,
  };

  const COMPARE_PALETTE = ['#0284c7', '#d95d24', '#0d9488', '#be123c', '#4f46e5', '#b45309'];

  // ---------- Formatters ----------
  function fmtBytes(b) {
    if (!Number.isFinite(b) || b <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
    let i = 0;
    let v = b;
    while (v >= 1024 && i < units.length - 1) {
      v /= 1024;
      i++;
    }
    return `${v >= 100 ? v.toFixed(0) : v >= 10 ? v.toFixed(1) : v.toFixed(2)} ${units[i]}`;
  }

  function fmtRate(bps) {
    if (!Number.isFinite(bps) || bps <= 0) return '0 B/s';
    const bits = bps * 8;
    if (bits >= 1e9) return `${(bits / 1e9).toFixed(2)} Gbps`;
    if (bits >= 1e6) return `${(bits / 1e6).toFixed(2)} Mbps`;
    if (bits >= 1e3) return `${(bits / 1e3).toFixed(1)} Kbps`;
    return `${Math.round(bps)} B/s`;
  }

  function fmtTimeShort(unixSec, range) {
    const d = new Date(unixSec * 1000);
    if (range === '7d' || range === '30d' || range === 'all') {
      return d.toLocaleDateString([], { month: 'short', day: 'numeric' }) + ' ' +
        d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', hour12: false });
    }
    return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', hour12: false });
  }

  function fmtDuration(sec) {
    if (!sec || sec <= 0) return '—';
    if (sec < 60) return `${sec}s`;
    if (sec < 3600) return `${Math.round(sec / 60)}m`;
    if (sec < 86400) return `${(sec / 3600).toFixed(sec % 3600 === 0 ? 0 : 1)}h`;
    return `${(sec / 86400).toFixed(1)}d`;
  }

  function fmtTimeFull(unixSec) {
    if (!unixSec) return '—';
    const d = new Date(unixSec * 1000);
    return d.toLocaleString([], {
      month: 'short', day: 'numeric',
      hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false
    });
  }

  function fmtRelative(unixSec) {
    if (!unixSec) return '—';
    const diff = Math.max(0, Math.floor(Date.now() / 1000) - unixSec);
    if (diff < 5) return 'just now';
    if (diff < 60) return `${diff}s ago`;
    if (diff < 3600) return `${Math.floor(diff / 60)}m ago`;
    if (diff < 86400) return `${Math.floor(diff / 3600)}h ago`;
    return `${Math.floor(diff / 86400)}d ago`;
  }

  function esc(str) {
    return String(str ?? '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function cssVar(name) {
    return getComputedStyle(document.documentElement).getPropertyValue(name).trim();
  }

  // ---------- API Fetching ----------
  async function apiGet(url) {
    const res = await fetch(url, { headers: { Accept: 'application/json' } });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    return res.json();
  }

  async function refreshAll() {
    if (state.activeView === 'cumulative') {
      await refreshCumulative();
      if (state.selectedAssetId) {
        await refreshDrawer(false);
      }
      return;
    }

    const vlanQ = state.vlan === 'all' ? '' : `&vlan=${encodeURIComponent(state.vlan)}`;
    const assetParams = new URLSearchParams({
      range: state.range,
      sort: state.sortBy,
      dir: state.sortDir,
      activity: state.activity,
    });
    if (state.vlan !== 'all') assetParams.set('vlan', state.vlan);
    if (state.search.trim()) assetParams.set('search', state.search.trim());

    try {
      const [overview, assetsResp, trace] = await Promise.all([
        apiGet(`/api/overview?range=${encodeURIComponent(state.range)}${vlanQ}`),
        apiGet(`/api/assets?${assetParams.toString()}`),
        apiGet(`/api/trace?range=${encodeURIComponent(state.range)}${vlanQ}`),
      ]);

      state.vlans = overview.vlans || [];
      state.assets = assetsResp.assets || [];
      state.mainTrace = trace;

      renderOverview(overview);
      renderVLANBreakdown(state.vlans);
      syncVLANSelect(state.vlans);
      renderAssetsTable(state.assets);
      drawDualTraceChart(
        document.getElementById('main-trace-canvas'),
        document.getElementById('main-chart-tooltip'),
        trace,
        state.chartMode,
        state.range
      );

      if (state.selectedAssetId) {
        await refreshDrawer(false);
      }
      if (state.pinnedIds.size >= 2) {
        await refreshCompare();
      }
    } catch (err) {
      console.error('NetLoad refresh failed:', err);
    }
  }

  async function refreshCumulative() {
    const params = new URLSearchParams({
      range: state.cumRange,
      sort: state.cumSortBy,
      dir: state.cumSortDir,
      metric: state.cumTopMetric,
      top: '6',
    });
    if (state.vlan !== 'all') params.set('vlan', state.vlan);
    if (state.cumSearch.trim()) params.set('search', state.cumSearch.trim());

    try {
      const [data, status] = await Promise.all([
        apiGet(`/api/cumulative?${params.toString()}`),
        apiGet('/api/status'),
      ]);
      state.cumData = data;
      state.vlans = (data.vlans || []).map((v) => ({
        vlan_id: v.vlan_id,
        name: v.name,
        color: v.color,
        asset_count: v.asset_count,
        inet_down_bytes: v.cum_down_bytes,
        inet_up_bytes: v.cum_up_bytes,
      }));
      renderCaptureBadge(status.capture || {});
      renderCumulativeView(data);
    } catch (err) {
      console.error('NetLoad cumulative refresh failed:', err);
    }
  }

  function renderCaptureBadge(cap) {
    const modeLabel = cap.mode === 'demo-simulator'
      ? 'Demo · Simulated Multi-VLAN'
      : cap.mode === 'pcap-replay'
        ? `PCAP · ${(cap.interfaces || [])[0] || ''}`
        : `AF_PACKET · ${(cap.interfaces || []).join(', ')}`;
    document.getElementById('capture-mode-badge').textContent = modeLabel;
  }

  // ---------- Overview & VLANs ----------
  function renderOverview(ov) {
    document.querySelectorAll('.range-label').forEach((el) => {
      el.textContent = state.range;
    });

    document.getElementById('kpi-down-rate').textContent = fmtRate(ov.live_down_bps);
    document.getElementById('kpi-up-rate').textContent = fmtRate(ov.live_up_bps);
    document.getElementById('kpi-down-total').textContent = fmtBytes(ov.total_down_bytes);
    document.getElementById('kpi-up-total').textContent = fmtBytes(ov.total_up_bytes);

    const td = ov.top_downloader;
    if (td && td.inet_down_bytes > 0) {
      document.getElementById('kpi-top-down-name').textContent = td.display_name;
      document.getElementById('kpi-top-down-val').textContent = fmtBytes(td.inet_down_bytes);
      document.getElementById('kpi-top-down-ip').textContent = td.ip || td.mac;
      document.getElementById('kpi-top-down-vlan').textContent = td.vlan_id === 0 ? 'Native' : `VLAN ${td.vlan_id}`;
    } else {
      document.getElementById('kpi-top-down-name').textContent = '—';
      document.getElementById('kpi-top-down-val').textContent = '0 B';
      document.getElementById('kpi-top-down-ip').textContent = '—';
      document.getElementById('kpi-top-down-vlan').textContent = '—';
    }

    const tu = ov.top_uploader;
    if (tu && tu.inet_up_bytes > 0) {
      document.getElementById('kpi-top-up-name').textContent = tu.display_name;
      document.getElementById('kpi-top-up-val').textContent = fmtBytes(tu.inet_up_bytes);
      document.getElementById('kpi-top-up-ip').textContent = tu.ip || tu.mac;
      document.getElementById('kpi-top-up-vlan').textContent = tu.vlan_id === 0 ? 'Native' : `VLAN ${tu.vlan_id}`;
    } else {
      document.getElementById('kpi-top-up-name').textContent = '—';
      document.getElementById('kpi-top-up-val').textContent = '0 B';
      document.getElementById('kpi-top-up-ip').textContent = '—';
      document.getElementById('kpi-top-up-vlan').textContent = '—';
    }

    const cap = ov.capture || {};
    const modeLabel = cap.mode === 'demo-simulator'
      ? 'Demo · Simulated Multi-VLAN'
      : cap.mode === 'pcap-replay'
        ? `PCAP · ${(cap.interfaces || [])[0] || ''}`
        : `AF_PACKET · ${(cap.interfaces || []).join(', ')}`;
    document.getElementById('capture-mode-badge').textContent = modeLabel;

    document.getElementById('vlan-count-pill').textContent = `${ov.vlan_count || 0} VLANs`;
    document.getElementById('asset-summary-text').textContent =
      `${state.assets.length} devices (${ov.active_asset_count || 0} active now)`;

    if (state.mainTrace) {
      document.getElementById('stat-peak-down').textContent = fmtRate(state.mainTrace.peak_down_bps);
      document.getElementById('stat-peak-up').textContent = fmtRate(state.mainTrace.peak_up_bps);
      document.getElementById('stat-avg-down').textContent = fmtRate(state.mainTrace.avg_down_bps);
      document.getElementById('stat-avg-up').textContent = fmtRate(state.mainTrace.avg_up_bps);
      document.getElementById('stat-lan-total').textContent = fmtBytes(ov.total_lan_bytes);
    }

    const chip = document.getElementById('active-vlan-chip');
    if (state.vlan !== 'all') {
      const vObj = state.vlans.find((v) => String(v.vlan_id) === String(state.vlan));
      document.getElementById('active-vlan-chip-text').textContent =
        vObj ? `VLAN ${vObj.vlan_id} · ${vObj.name}` : `VLAN ${state.vlan}`;
      chip.classList.remove('hidden');
    } else {
      chip.classList.add('hidden');
    }
  }

  function renderVLANBreakdown(vlans) {
    const list = document.getElementById('vlan-list');
    if (!vlans.length) {
      list.innerHTML = '<div class="empty-cell">No VLAN traffic observed yet.</div>';
      return;
    }

    const maxTotal = Math.max(1, ...vlans.map((v) => (v.inet_down_bytes || 0) + (v.inet_up_bytes || 0)));
    list.innerHTML = vlans.map((v) => {
      const total = (v.inet_down_bytes || 0) + (v.inet_up_bytes || 0);
      const downPct = (v.inet_down_bytes || 0) / maxTotal * 100;
      const upPct = (v.inet_up_bytes || 0) / maxTotal * 100;
      const isActive = String(state.vlan) === String(v.vlan_id);
      const tagLabel = v.vlan_id === 0 ? 'Native' : `VID ${v.vlan_id}`;

      return `
        <button type="button" class="vlan-row ${isActive ? 'active' : ''}" data-vlan-id="${v.vlan_id}">
          <div class="vlan-row-top">
            <div class="vlan-ident">
              <span class="vlan-dot" style="background:${esc(v.color || '#475569')}"></span>
              <span class="vlan-name">${esc(v.name)}</span>
              <span class="vlan-tag mono">${tagLabel} · ${v.asset_count}</span>
            </div>
            <div class="vlan-totals mono">
              <span class="text-down">↓ ${fmtBytes(v.inet_down_bytes)}</span>
              <span class="text-up">↑ ${fmtBytes(v.inet_up_bytes)}</span>
            </div>
          </div>
          <div class="vlan-bar-track" title="Total: ${fmtBytes(total)}">
            <div class="vlan-bar-down" style="width:${downPct.toFixed(2)}%"></div>
            <div class="vlan-bar-up" style="width:${upPct.toFixed(2)}%"></div>
          </div>
        </button>
      `;
    }).join('');

    list.querySelectorAll('.vlan-row').forEach((btn) => {
      btn.addEventListener('click', () => {
        const vid = btn.getAttribute('data-vlan-id');
        state.vlan = String(state.vlan) === vid ? 'all' : vid;
        document.getElementById('filter-vlan').value = state.vlan;
        refreshAll();
      });
    });
  }

  function syncVLANSelect(vlans) {
    const sel = document.getElementById('filter-vlan');
    const prev = state.vlan;
    const opts = ['<option value="all">All VLANs</option>'];
    for (const v of vlans) {
      const label = v.vlan_id === 0 ? `Native — ${v.name}` : `VLAN ${v.vlan_id} — ${v.name}`;
      opts.push(`<option value="${v.vlan_id}">${esc(label)}</option>`);
    }
    sel.innerHTML = opts.join('');
    sel.value = prev;
  }

  // ---------- Sortable Assets Table ----------
  function renderAssetsTable(assets) {
    const tbody = document.getElementById('asset-tbody');
    if (!assets.length) {
      tbody.innerHTML = '<tr><td colspan="12" class="empty-cell">No assets match the current filter.</td></tr>';
      return;
    }

    const maxDown = Math.max(1, ...assets.map((a) => a.inet_down_bytes || 0));
    const maxUp = Math.max(1, ...assets.map((a) => a.inet_up_bytes || 0));

    tbody.innerHTML = assets.map((a, idx) => {
      const total = a.inet_total_bytes || 0;
      const downShare = total > 0 ? Math.round((a.inet_down_bytes / total) * 100) : 0;
      const upShare = total > 0 ? 100 - downShare : 0;
      const downBar = ((a.inet_down_bytes || 0) / maxDown) * 100;
      const upBar = ((a.inet_up_bytes || 0) / maxUp) * 100;
      const checked = state.pinnedIds.has(a.id) ? 'checked' : '';
      const selected = state.selectedAssetId === a.id ? 'selected-row' : '';
      const subParts = [a.ip, a.mac, a.vendor].filter(Boolean).join(' · ');

      return `
        <tr data-asset-id="${esc(a.id)}" class="${selected}">
          <td class="col-check">
            <input type="checkbox" class="pin-check" data-asset-id="${esc(a.id)}" ${checked} aria-label="Compare ${esc(a.display_name)}">
          </td>
          <td>
            <div class="device-cell">
              <span class="device-name">${esc(a.display_name)}</span>
              <span class="device-sub mono">${esc(subParts)}</span>
            </div>
          </td>
          <td>
            <span class="vlan-pill">
              <span class="vlan-dot" style="background:${esc(a.vlan_color || '#475569')}"></span>
              ${a.vlan_id === 0 ? 'Native' : `VLAN ${a.vlan_id}`}
            </span>
          </td>
          <td class="num mono text-down">${fmtRate(a.down_rate_bps)}</td>
          <td class="num mono text-up">${fmtRate(a.up_rate_bps)}</td>
          <td class="num">
            <div class="vol-cell">
              <span class="mono">${fmtBytes(a.inet_down_bytes)}</span>
              <div class="vol-bar"><div class="vol-bar-fill-down" style="width:${downBar.toFixed(1)}%"></div></div>
            </div>
          </td>
          <td class="num">
            <div class="vol-cell">
              <span class="mono">${fmtBytes(a.inet_up_bytes)}</span>
              <div class="vol-bar"><div class="vol-bar-fill-up" style="width:${upBar.toFixed(1)}%"></div></div>
            </div>
          </td>
          <td class="num mono"><strong>${fmtBytes(total)}</strong></td>
          <td>
            <div class="split-wrap">
              <div class="split-bar">
                <div class="vlan-bar-down" style="width:${downShare}%"></div>
                <div class="vlan-bar-up" style="width:${upShare}%"></div>
              </div>
              <div class="split-labels mono">
                <span>↓${downShare}%</span>
                <span>↑${upShare}%</span>
              </div>
            </div>
          </td>
          <td class="col-spark"><canvas class="spark-canvas" data-idx="${idx}" width="64" height="24"></canvas></td>
          <td class="num mono" style="color:var(--text-muted)">${fmtBytes(a.lan_bytes)}</td>
          <td class="num mono" style="color:var(--text-muted)">${fmtRelative(a.last_seen)}</td>
        </tr>
      `;
    }).join('');

    // Draw inline 30s sparklines
    tbody.querySelectorAll('.spark-canvas').forEach((cv) => {
      const idx = Number(cv.getAttribute('data-idx'));
      drawSparkline(cv, assets[idx]?.sparkline || []);
    });

    // Wire pin checkboxes
    tbody.querySelectorAll('.pin-check').forEach((cb) => {
      cb.addEventListener('click', (e) => e.stopPropagation());
      cb.addEventListener('change', () => {
        const id = cb.getAttribute('data-asset-id');
        if (cb.checked) {
          if (state.pinnedIds.size >= 6) {
            cb.checked = false;
            return;
          }
          state.pinnedIds.add(id);
        } else {
          state.pinnedIds.delete(id);
        }
        updateCompareVisibility();
      });
    });

    // Wire row click -> open Asset Historical Trace Drawer
    tbody.querySelectorAll('tr[data-asset-id]').forEach((row) => {
      row.addEventListener('click', () => {
        const id = row.getAttribute('data-asset-id');
        openAssetDrawer(id);
      });
    });
  }

  function drawSparkline(canvas, data) {
    const ctx = canvas.getContext('2d');
    const w = canvas.width;
    const h = canvas.height;
    ctx.clearRect(0, 0, w, h);
    if (!data || data.length < 2) {
      ctx.strokeStyle = cssVar('--border');
      ctx.beginPath();
      ctx.moveTo(0, h - 2);
      ctx.lineTo(w, h - 2);
      ctx.stroke();
      return;
    }
    const maxVal = Math.max(1, ...data);
    const stepX = w / (data.length - 1);
    const color = cssVar('--down');

    ctx.beginPath();
    data.forEach((v, i) => {
      const x = i * stepX;
      const y = h - 2 - (v / maxVal) * (h - 5);
      if (i === 0) ctx.moveTo(x, y);
      else ctx.lineTo(x, y);
    });
    ctx.strokeStyle = color;
    ctx.lineWidth = 1.5;
    ctx.stroke();

    ctx.lineTo(w, h);
    ctx.lineTo(0, h);
    ctx.closePath();
    ctx.fillStyle = cssVar('--down-soft');
    ctx.fill();
  }

  // ---------- High-DPI Dual Download/Upload Canvas Chart ----------
  function drawDualTraceChart(canvas, tooltipEl, trace, mode, rangeLabel) {
    if (!canvas || !trace || !trace.points || trace.points.length === 0) return;

    const dpr = window.devicePixelRatio || 1;
    const rect = canvas.getBoundingClientRect();
    const width = Math.max(300, Math.floor(rect.width));
    const height = Number(canvas.getAttribute('height')) || 230;
    canvas.width = width * dpr;
    canvas.height = height * dpr;

    const ctx = canvas.getContext('2d');
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);

    const pts = trace.points;
    const maxDown = Math.max(1024, ...pts.map((p) => p.down_rate_bps || 0));
    const maxUp = Math.max(1024, ...pts.map((p) => p.up_rate_bps || 0));
    const maxCombined = Math.max(maxDown, maxUp) * 1.12;

    ctx.font = '11px ' + cssVar('--font-mono');
    const sampleLbl = (mode === 'mirrored' ? '↓ ' : '') + fmtRate(maxCombined);
    const leftPad = Math.max(76, Math.ceil(ctx.measureText(sampleLbl).width) + 16);
    const pad = { top: 14, right: 16, bottom: 28, left: leftPad };
    const plotW = width - pad.left - pad.right;
    const plotH = height - pad.top - pad.bottom;

    const colDown = cssVar('--down');
    const colDownFill = cssVar('--down-soft');
    const colUp = cssVar('--up');
    const colUpFill = cssVar('--up-soft');
    const colGrid = cssVar('--chart-grid');
    const colAxis = cssVar('--chart-axis');
    const colText = cssVar('--text-muted');

    function xFor(i) {
      if (pts.length === 1) return pad.left + plotW / 2;
      return pad.left + (i / (pts.length - 1)) * plotW;
    }

    function render(hoverIdx) {
      ctx.clearRect(0, 0, width, height);
      ctx.font = '11px ' + cssVar('--font-mono');
      ctx.textBaseline = 'middle';

      if (mode === 'mirrored') {
        const midY = pad.top + plotH * 0.5;
        const halfH = plotH * 0.5;
        const scaleMax = maxCombined;

        // Gridlines & Y labels
        const ticks = [1, 0.5, 0, -0.5, -1];
        ticks.forEach((t) => {
          const y = midY - t * halfH;
          ctx.strokeStyle = t === 0 ? cssVar('--border-strong') : colGrid;
          ctx.lineWidth = t === 0 ? 1.2 : 1;
          ctx.beginPath();
          ctx.moveTo(pad.left, y);
          ctx.lineTo(width - pad.right, y);
          ctx.stroke();

          ctx.fillStyle = t > 0 ? colDown : t < 0 ? colUp : colText;
          ctx.textAlign = 'right';
          const lbl = t === 0 ? '0' : `${t > 0 ? '↓ ' : '↑ '}${fmtRate(Math.abs(t) * scaleMax)}`;
          ctx.fillText(lbl, pad.left - 8, y);
        });

        // Download area (above midY)
        ctx.beginPath();
        ctx.moveTo(xFor(0), midY);
        pts.forEach((p, i) => {
          const y = midY - ((p.down_rate_bps || 0) / scaleMax) * halfH;
          ctx.lineTo(xFor(i), y);
        });
        ctx.lineTo(xFor(pts.length - 1), midY);
        ctx.closePath();
        ctx.fillStyle = colDownFill;
        ctx.fill();

        ctx.beginPath();
        pts.forEach((p, i) => {
          const y = midY - ((p.down_rate_bps || 0) / scaleMax) * halfH;
          if (i === 0) ctx.moveTo(xFor(i), y);
          else ctx.lineTo(xFor(i), y);
        });
        ctx.strokeStyle = colDown;
        ctx.lineWidth = 1.8;
        ctx.stroke();

        // Upload area (below midY)
        ctx.beginPath();
        ctx.moveTo(xFor(0), midY);
        pts.forEach((p, i) => {
          const y = midY + ((p.up_rate_bps || 0) / scaleMax) * halfH;
          ctx.lineTo(xFor(i), y);
        });
        ctx.lineTo(xFor(pts.length - 1), midY);
        ctx.closePath();
        ctx.fillStyle = colUpFill;
        ctx.fill();

        ctx.beginPath();
        pts.forEach((p, i) => {
          const y = midY + ((p.up_rate_bps || 0) / scaleMax) * halfH;
          if (i === 0) ctx.moveTo(xFor(i), y);
          else ctx.lineTo(xFor(i), y);
        });
        ctx.strokeStyle = colUp;
        ctx.lineWidth = 1.8;
        ctx.stroke();

        // Hover crosshair & dots
        if (hoverIdx >= 0 && hoverIdx < pts.length) {
          const x = xFor(hoverIdx);
          const p = pts[hoverIdx];
          ctx.strokeStyle = colAxis;
          ctx.setLineDash([3, 3]);
          ctx.beginPath();
          ctx.moveTo(x, pad.top);
          ctx.lineTo(x, pad.top + plotH);
          ctx.stroke();
          ctx.setLineDash([]);

          drawDot(ctx, x, midY - ((p.down_rate_bps || 0) / scaleMax) * halfH, colDown);
          drawDot(ctx, x, midY + ((p.up_rate_bps || 0) / scaleMax) * halfH, colUp);
        }
      } else {
        // Overlay mode (both positive from baseline)
        const baseY = pad.top + plotH;
        const scaleMax = maxCombined;

        for (let step = 0; step <= 4; step++) {
          const frac = step / 4;
          const y = baseY - frac * plotH;
          ctx.strokeStyle = step === 0 ? cssVar('--border-strong') : colGrid;
          ctx.lineWidth = 1;
          ctx.beginPath();
          ctx.moveTo(pad.left, y);
          ctx.lineTo(width - pad.right, y);
          ctx.stroke();

          ctx.fillStyle = colText;
          ctx.textAlign = 'right';
          ctx.fillText(step === 0 ? '0' : fmtRate(frac * scaleMax), pad.left - 8, y);
        }

        // Download
        ctx.beginPath();
        ctx.moveTo(xFor(0), baseY);
        pts.forEach((p, i) => ctx.lineTo(xFor(i), baseY - ((p.down_rate_bps || 0) / scaleMax) * plotH));
        ctx.lineTo(xFor(pts.length - 1), baseY);
        ctx.closePath();
        ctx.fillStyle = colDownFill;
        ctx.fill();

        ctx.beginPath();
        pts.forEach((p, i) => {
          const y = baseY - ((p.down_rate_bps || 0) / scaleMax) * plotH;
          if (i === 0) ctx.moveTo(xFor(i), y);
          else ctx.lineTo(xFor(i), y);
        });
        ctx.strokeStyle = colDown;
        ctx.lineWidth = 2;
        ctx.stroke();

        // Upload
        ctx.beginPath();
        ctx.moveTo(xFor(0), baseY);
        pts.forEach((p, i) => ctx.lineTo(xFor(i), baseY - ((p.up_rate_bps || 0) / scaleMax) * plotH));
        ctx.lineTo(xFor(pts.length - 1), baseY);
        ctx.closePath();
        ctx.fillStyle = colUpFill;
        ctx.fill();

        ctx.beginPath();
        pts.forEach((p, i) => {
          const y = baseY - ((p.up_rate_bps || 0) / scaleMax) * plotH;
          if (i === 0) ctx.moveTo(xFor(i), y);
          else ctx.lineTo(xFor(i), y);
        });
        ctx.strokeStyle = colUp;
        ctx.lineWidth = 2;
        ctx.stroke();

        if (hoverIdx >= 0 && hoverIdx < pts.length) {
          const x = xFor(hoverIdx);
          const p = pts[hoverIdx];
          ctx.strokeStyle = colAxis;
          ctx.setLineDash([3, 3]);
          ctx.beginPath();
          ctx.moveTo(x, pad.top);
          ctx.lineTo(x, baseY);
          ctx.stroke();
          ctx.setLineDash([]);

          drawDot(ctx, x, baseY - ((p.down_rate_bps || 0) / scaleMax) * plotH, colDown);
          drawDot(ctx, x, baseY - ((p.up_rate_bps || 0) / scaleMax) * plotH, colUp);
        }
      }

      // X-axis time ticks
      ctx.fillStyle = colText;
      ctx.textAlign = 'center';
      ctx.textBaseline = 'top';
      const labelCount = Math.min(6, pts.length);
      for (let k = 0; k < labelCount; k++) {
        const idx = Math.round((k / Math.max(1, labelCount - 1)) * (pts.length - 1));
        ctx.fillText(fmtTimeShort(pts[idx].ts, rangeLabel), xFor(idx), pad.top + plotH + 8);
      }
    }

    render(-1);

    canvas.onmousemove = (ev) => {
      const r = canvas.getBoundingClientRect();
      const mx = ev.clientX - r.left;
      const rel = (mx - pad.left) / plotW;
      const idx = Math.max(0, Math.min(pts.length - 1, Math.round(rel * (pts.length - 1))));
      render(idx);

      const p = pts[idx];
      tooltipEl.innerHTML = `
        <div class="tt-time mono">${fmtTimeFull(p.ts)}</div>
        <div class="tt-row">
          <span class="tt-label"><i class="swatch swatch-down"></i>Download</span>
          <strong class="mono text-down">${fmtRate(p.down_rate_bps)} (${fmtBytes(p.inet_down_bytes)})</strong>
        </div>
        <div class="tt-row">
          <span class="tt-label"><i class="swatch swatch-up"></i>Upload</span>
          <strong class="mono text-up">${fmtRate(p.up_rate_bps)} (${fmtBytes(p.inet_up_bytes)})</strong>
        </div>
        <div class="tt-row">
          <span class="tt-label">Local LAN</span>
          <span class="mono">${fmtBytes(p.lan_bytes)}</span>
        </div>
      `;
      tooltipEl.classList.remove('hidden');
      const tx = Math.min(r.width - tooltipEl.offsetWidth - 12, Math.max(12, mx + 14));
      tooltipEl.style.left = `${tx}px`;
      tooltipEl.style.top = '12px';
    };

    canvas.onmouseleave = () => {
      render(-1);
      tooltipEl.classList.add('hidden');
    };
  }

  function drawDot(ctx, x, y, color) {
    ctx.beginPath();
    ctx.arc(x, y, 4, 0, Math.PI * 2);
    ctx.fillStyle = color;
    ctx.fill();
    ctx.lineWidth = 1.5;
    ctx.strokeStyle = cssVar('--surface');
    ctx.stroke();
  }

  // ---------- Compare Multi-Asset Historical Traces ----------
  function updateCompareVisibility() {
    const sec = document.getElementById('compare-section');
    document.getElementById('compare-count').textContent = state.pinnedIds.size;
    if (state.pinnedIds.size >= 2) {
      sec.classList.remove('hidden');
      refreshCompare();
    } else {
      sec.classList.add('hidden');
    }
  }

  async function refreshCompare() {
    if (state.pinnedIds.size < 2) return;
    const ids = Array.from(state.pinnedIds).join(',');
    try {
      const data = await apiGet(`/api/compare?ids=${encodeURIComponent(ids)}&range=${encodeURIComponent(state.range)}`);
      state.compareSeries = data.series || [];
      renderCompareLegend(state.compareSeries);
      drawCompareChart(state.compareSeries);
    } catch (err) {
      console.error('Compare fetch failed:', err);
    }
  }

  function renderCompareLegend(series) {
    const el = document.getElementById('compare-legend');
    el.innerHTML = series.map((s, i) => `
      <span class="legend-item">
        <i class="swatch" style="background:${COMPARE_PALETTE[i % COMPARE_PALETTE.length]}"></i>
        ${esc(s.display_name)} <span class="mono" style="color:var(--text-muted)">(${s.vlan_id === 0 ? 'Native' : 'V' + s.vlan_id})</span>
      </span>
    `).join('');
  }

  function drawCompareChart(series) {
    const canvas = document.getElementById('compare-trace-canvas');
    const tooltipEl = document.getElementById('compare-chart-tooltip');
    if (!canvas || !series.length || !series[0].points.length) return;

    const dpr = window.devicePixelRatio || 1;
    const rect = canvas.getBoundingClientRect();
    const width = Math.max(300, Math.floor(rect.width));
    const height = Number(canvas.getAttribute('height')) || 210;
    canvas.width = width * dpr;
    canvas.height = height * dpr;

    const ctx = canvas.getContext('2d');
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);

    const nPts = series[0].points.length;

    const valOf = (pt) => {
      if (state.compareMetric === 'up') return pt.up_rate_bps || 0;
      if (state.compareMetric === 'total') return (pt.down_rate_bps || 0) + (pt.up_rate_bps || 0);
      return pt.down_rate_bps || 0;
    };

    let maxVal = 1024;
    series.forEach((s) => s.points.forEach((p) => { maxVal = Math.max(maxVal, valOf(p)); }));
    maxVal *= 1.12;

    ctx.font = '11px ' + cssVar('--font-mono');
    const leftPad = Math.max(76, Math.ceil(ctx.measureText(fmtRate(maxVal)).width) + 16);
    const pad = { top: 14, right: 16, bottom: 26, left: leftPad };
    const plotW = width - pad.left - pad.right;
    const plotH = height - pad.top - pad.bottom;
    const baseY = pad.top + plotH;

    const xFor = (i) => pad.left + (i / Math.max(1, nPts - 1)) * plotW;

    function render(hoverIdx) {
      ctx.clearRect(0, 0, width, height);
      ctx.font = '11px ' + cssVar('--font-mono');
      ctx.textBaseline = 'middle';

      for (let step = 0; step <= 4; step++) {
        const frac = step / 4;
        const y = baseY - frac * plotH;
        ctx.strokeStyle = step === 0 ? cssVar('--border-strong') : cssVar('--chart-grid');
        ctx.beginPath();
        ctx.moveTo(pad.left, y);
        ctx.lineTo(width - pad.right, y);
        ctx.stroke();

        ctx.fillStyle = cssVar('--text-muted');
        ctx.textAlign = 'right';
        ctx.fillText(step === 0 ? '0' : fmtRate(frac * maxVal), pad.left - 8, y);
      }

      series.forEach((s, si) => {
        const col = COMPARE_PALETTE[si % COMPARE_PALETTE.length];
        ctx.beginPath();
        s.points.forEach((p, i) => {
          const y = baseY - (valOf(p) / maxVal) * plotH;
          if (i === 0) ctx.moveTo(xFor(i), y);
          else ctx.lineTo(xFor(i), y);
        });
        ctx.strokeStyle = col;
        ctx.lineWidth = 2;
        ctx.stroke();
      });

      if (hoverIdx >= 0 && hoverIdx < nPts) {
        const x = xFor(hoverIdx);
        ctx.strokeStyle = cssVar('--chart-axis');
        ctx.setLineDash([3, 3]);
        ctx.beginPath();
        ctx.moveTo(x, pad.top);
        ctx.lineTo(x, baseY);
        ctx.stroke();
        ctx.setLineDash([]);

        series.forEach((s, si) => {
          const col = COMPARE_PALETTE[si % COMPARE_PALETTE.length];
          const y = baseY - (valOf(s.points[hoverIdx]) / maxVal) * plotH;
          drawDot(ctx, x, y, col);
        });
      }

      ctx.fillStyle = cssVar('--text-muted');
      ctx.textAlign = 'center';
      ctx.textBaseline = 'top';
      const labelCount = Math.min(6, nPts);
      for (let k = 0; k < labelCount; k++) {
        const idx = Math.round((k / Math.max(1, labelCount - 1)) * (nPts - 1));
        ctx.fillText(fmtTimeShort(series[0].points[idx].ts, state.range), xFor(idx), baseY + 7);
      }
    }

    render(-1);

    canvas.onmousemove = (ev) => {
      const r = canvas.getBoundingClientRect();
      const mx = ev.clientX - r.left;
      const idx = Math.max(0, Math.min(nPts - 1, Math.round(((mx - pad.left) / plotW) * (nPts - 1))));
      render(idx);

      const rows = series.map((s, si) => `
        <div class="tt-row">
          <span class="tt-label"><i class="swatch" style="background:${COMPARE_PALETTE[si % COMPARE_PALETTE.length]}"></i>${esc(s.display_name)}</span>
          <strong class="mono">${fmtRate(valOf(s.points[idx]))}</strong>
        </div>
      `).join('');

      tooltipEl.innerHTML = `<div class="tt-time mono">${fmtTimeFull(series[0].points[idx].ts)}</div>${rows}`;
      tooltipEl.classList.remove('hidden');
      const tx = Math.min(r.width - tooltipEl.offsetWidth - 12, Math.max(12, mx + 14));
      tooltipEl.style.left = `${tx}px`;
      tooltipEl.style.top = '12px';
    };

    canvas.onmouseleave = () => {
      render(-1);
      tooltipEl.classList.add('hidden');
    };
  }

  // ---------- Cumulative Over Time View ----------
  function renderCumulativeView(data) {
    const rangeTxt = state.cumRange === 'all' ? 'All Time' : state.cumRange;
    document.querySelectorAll('.cum-range-label').forEach((el) => {
      el.textContent = rangeTxt;
    });

    document.getElementById('cum-kpi-down-total').textContent = fmtBytes(data.total_down_bytes);
    document.getElementById('cum-kpi-down-pct').textContent = `${(data.down_share_pct || 0).toFixed(1)}% ↓`;
    document.getElementById('cum-kpi-up-total').textContent = fmtBytes(data.total_up_bytes);
    document.getElementById('cum-kpi-up-pct').textContent = `${(data.up_share_pct || 0).toFixed(1)}% ↑`;
    document.getElementById('cum-kpi-inet-total').textContent = fmtBytes(data.total_inet_bytes);
    document.getElementById('cum-kpi-burn').textContent = `${fmtBytes(data.burn_rate_bytes_per_day)}/day`;
    document.getElementById('cum-kpi-peak-val').textContent = fmtBytes(data.peak_bucket_bytes);
    document.getElementById('cum-kpi-peak-time').textContent = data.peak_bucket_ts ? fmtTimeShort(data.peak_bucket_ts, state.cumRange) : '—';
    document.getElementById('cum-kpi-lan-total').textContent = fmtBytes(data.total_lan_bytes);

    const vlanObj = state.vlan === 'all' ? null : (data.vlans || []).find((v) => String(v.vlan_id) === String(state.vlan));
    document.getElementById('cum-kpi-scope').textContent = vlanObj
      ? (vlanObj.vlan_id === 0 ? 'Native VLAN' : `VLAN ${vlanObj.vlan_id}`)
      : `${data.vlan_count || 0} VLANs`;

    // Sync active VLAN filter chip in topbar
    const chip = document.getElementById('active-vlan-chip');
    if (state.vlan !== 'all') {
      document.getElementById('active-vlan-chip-text').textContent =
        vlanObj ? `VLAN ${vlanObj.vlan_id} · ${vlanObj.name}` : `VLAN ${state.vlan}`;
      chip.classList.remove('hidden');
    } else {
      chip.classList.add('hidden');
    }

    // Export URLs
    const vlanQ = state.vlan === 'all' ? '' : `&vlan=${encodeURIComponent(state.vlan)}`;
    document.getElementById('btn-cum-export-csv').href = `/api/cumulative/export?range=${encodeURIComponent(state.cumRange)}${vlanQ}&format=csv`;
    document.getElementById('btn-cum-export-json').href = `/api/cumulative/export?range=${encodeURIComponent(state.cumRange)}${vlanQ}&format=json`;

    // Footer telemetry
    const spanSec = Math.max(0, (data.to || 0) - (data.from || 0));
    document.getElementById('cum-stat-span').textContent = fmtDuration(spanSec);
    document.getElementById('cum-stat-bucket').textContent = fmtDuration(data.bucket_sec);
    document.getElementById('cum-stat-assets').textContent = String(data.asset_count || 0);
    document.getElementById('cum-stat-burn').textContent = `${fmtBytes(data.burn_rate_bytes_per_day)}/day`;
    document.getElementById('cum-vlan-count-pill').textContent = `${data.vlan_count || 0} VLANs`;
    document.getElementById('cum-asset-summary').textContent =
      `${(data.assets || []).length} devices contributing ${fmtBytes(data.total_inet_bytes)} total Internet volume (${rangeTxt})`;

    // Sync VLAN select dropdown
    const sel = document.getElementById('cum-filter-vlan');
    const opts = ['<option value="all">All VLANs</option>'];
    (data.vlans || []).forEach((v) => {
      const label = v.vlan_id === 0 ? `Native — ${v.name}` : `VLAN ${v.vlan_id} — ${v.name}`;
      opts.push(`<option value="${v.vlan_id}">${esc(label)}</option>`);
    });
    sel.innerHTML = opts.join('');
    sel.value = state.vlan;

    renderCumulativeVLANs(data.vlans || []);
    renderCumulativeLegend(data);
    drawCumulativeMainChart(data);
    drawIntervalBarsChart(data);
    renderCumulativeTable(data.assets || []);
  }

  function renderCumulativeLegend(data) {
    const el = document.getElementById('cum-chart-legend');
    const topMetricGroup = document.getElementById('cum-top-metric-group');
    if (state.cumChartMode === 'top_assets') {
      topMetricGroup.classList.remove('hidden');
      const top = data.top_assets || [];
      el.innerHTML = top.map((s, i) => `
        <span class="legend-item">
          <i class="swatch" style="background:${COMPARE_PALETTE[i % COMPARE_PALETTE.length]}"></i>
          ${esc(s.display_name)} <span class="mono" style="color:var(--text-muted)">(${s.share_pct.toFixed(1)}%)</span>
        </span>
      `).join('');
    } else {
      topMetricGroup.classList.add('hidden');
      el.innerHTML = `
        <span class="legend-item"><i class="swatch swatch-down"></i>Cumulative Download</span>
        <span class="legend-item"><i class="swatch swatch-up"></i>Cumulative Upload</span>
        ${state.cumChartMode === 'curves' ? '<span class="legend-item"><i class="swatch" style="background:var(--text-muted)"></i>Combined Total</span>' : ''}
      `;
    }
  }

  function renderCumulativeVLANs(vlans) {
    const list = document.getElementById('cum-vlan-list');
    if (!vlans.length) {
      list.innerHTML = '<div class="empty-cell">No VLAN data in this time window.</div>';
      return;
    }
    const maxTotal = Math.max(1, ...vlans.map((v) => v.cum_total_bytes || 0));
    list.innerHTML = vlans.map((v) => {
      const downPct = ((v.cum_down_bytes || 0) / maxTotal) * 100;
      const upPct = ((v.cum_up_bytes || 0) / maxTotal) * 100;
      const isActive = String(state.vlan) === String(v.vlan_id);
      const tagLabel = v.vlan_id === 0 ? 'Native' : `VID ${v.vlan_id}`;
      return `
        <button type="button" class="vlan-row ${isActive ? 'active' : ''}" data-vlan-id="${v.vlan_id}">
          <div class="vlan-row-top">
            <div class="vlan-ident">
              <span class="vlan-dot" style="background:${esc(v.color || '#475569')}"></span>
              <span class="vlan-name">${esc(v.name)}</span>
              <span class="vlan-tag mono">${tagLabel} · ${v.share_pct.toFixed(1)}%</span>
            </div>
            <div class="vlan-totals mono">
              <span class="text-down">↓ ${fmtBytes(v.cum_down_bytes)}</span>
              <span class="text-up">↑ ${fmtBytes(v.cum_up_bytes)}</span>
            </div>
          </div>
          <div class="vlan-bar-track" title="Total: ${fmtBytes(v.cum_total_bytes)} (${v.share_pct.toFixed(1)}%)">
            <div class="vlan-bar-down" style="width:${downPct.toFixed(2)}%"></div>
            <div class="vlan-bar-up" style="width:${upPct.toFixed(2)}%"></div>
          </div>
        </button>
      `;
    }).join('');

    list.querySelectorAll('.vlan-row').forEach((btn) => {
      btn.addEventListener('click', () => {
        const vid = btn.getAttribute('data-vlan-id');
        state.vlan = String(state.vlan) === vid ? 'all' : vid;
        document.getElementById('filter-vlan').value = state.vlan;
        document.getElementById('cum-filter-vlan').value = state.vlan;
        refreshAll();
      });
    });
  }

  function renderCumulativeTable(assets) {
    const tbody = document.getElementById('cum-asset-tbody');
    if (!assets.length) {
      tbody.innerHTML = '<tr><td colspan="10" class="empty-cell">No cumulative device activity in this window.</td></tr>';
      return;
    }
    const maxDown = Math.max(1, ...assets.map((a) => a.cum_down_bytes || 0));
    const maxUp = Math.max(1, ...assets.map((a) => a.cum_up_bytes || 0));

    tbody.innerHTML = assets.map((a, idx) => {
      const total = a.cum_total_bytes || 0;
      const upShare = Math.round(a.up_ratio_pct || 0);
      const downShare = total > 0 ? 100 - upShare : 0;
      const downBar = ((a.cum_down_bytes || 0) / maxDown) * 100;
      const upBar = ((a.cum_up_bytes || 0) / maxUp) * 100;
      const subParts = [a.ip, a.mac, a.vendor].filter(Boolean).join(' · ');

      return `
        <tr data-asset-id="${esc(a.id)}" class="${state.selectedAssetId === a.id ? 'selected-row' : ''}">
          <td>
            <div class="device-cell">
              <span class="device-name">${esc(a.display_name)}</span>
              <span class="device-sub mono">${esc(subParts)}</span>
            </div>
          </td>
          <td>
            <span class="vlan-pill">
              <span class="vlan-dot" style="background:${esc(a.vlan_color || '#475569')}"></span>
              ${a.vlan_id === 0 ? 'Native' : `VLAN ${a.vlan_id}`}
            </span>
          </td>
          <td class="num">
            <div class="vol-cell">
              <span class="mono text-down">${fmtBytes(a.cum_down_bytes)}</span>
              <div class="vol-bar"><div class="vol-bar-fill-down" style="width:${downBar.toFixed(1)}%"></div></div>
            </div>
          </td>
          <td class="num">
            <div class="vol-cell">
              <span class="mono text-up">${fmtBytes(a.cum_up_bytes)}</span>
              <div class="vol-bar"><div class="vol-bar-fill-up" style="width:${upBar.toFixed(1)}%"></div></div>
            </div>
          </td>
          <td class="num mono"><strong>${fmtBytes(total)}</strong></td>
          <td>
            <div class="share-cell">
              <div class="share-track"><div class="share-fill" style="width:${Math.min(100, a.share_pct || 0).toFixed(1)}%"></div></div>
              <span class="share-val mono">${(a.share_pct || 0).toFixed(1)}%</span>
            </div>
          </td>
          <td>
            <div class="split-wrap">
              <div class="split-bar">
                <div class="vlan-bar-down" style="width:${downShare}%"></div>
                <div class="vlan-bar-up" style="width:${upShare}%"></div>
              </div>
              <div class="split-labels mono">
                <span>↓${downShare}%</span>
                <span>↑${upShare}%</span>
              </div>
            </div>
          </td>
          <td class="num mono">${fmtBytes(a.peak_bucket_bytes)}</td>
          <td class="col-spark"><canvas class="cum-spark-canvas" data-idx="${idx}" width="64" height="24"></canvas></td>
          <td class="num mono" style="color:var(--text-muted)">${fmtBytes(a.lan_bytes)}</td>
        </tr>
      `;
    }).join('');

    tbody.querySelectorAll('.cum-spark-canvas').forEach((cv) => {
      const idx = Number(cv.getAttribute('data-idx'));
      drawSparkline(cv, assets[idx]?.cum_sparkline || []);
    });

    tbody.querySelectorAll('tr[data-asset-id]').forEach((row) => {
      row.addEventListener('click', () => {
        openAssetDrawer(row.getAttribute('data-asset-id'), 'cumulative');
      });
    });
  }

  function drawCumulativeMainChart(data) {
    const canvas = document.getElementById('cum-main-canvas');
    const tooltipEl = document.getElementById('cum-main-tooltip');
    if (!canvas || !data || !data.points || !data.points.length) return;

    const pts = data.points;
    const dpr = window.devicePixelRatio || 1;
    const rect = canvas.getBoundingClientRect();
    const width = Math.max(300, Math.floor(rect.width));
    const height = Number(canvas.getAttribute('height')) || 250;
    canvas.width = width * dpr;
    canvas.height = height * dpr;

    const ctx = canvas.getContext('2d');
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);

    const mode = state.cumChartMode;
    const topAssets = data.top_assets || [];
    const topSeriesVal = (s, i) => {
      if (state.cumTopMetric === 'down') return s.cum_down_points[i] || 0;
      if (state.cumTopMetric === 'up') return s.cum_up_points[i] || 0;
      return s.cum_total_points[i] || 0;
    };

    let maxY = 1024;
    if (mode === 'top_assets') {
      topAssets.forEach((s) => {
        const last = topSeriesVal(s, pts.length - 1);
        if (last > maxY) maxY = last;
      });
    } else {
      const lastPt = pts[pts.length - 1];
      maxY = Math.max(1024, lastPt.cum_total_bytes || 0);
    }
    maxY *= 1.1;

    ctx.font = '11px ' + cssVar('--font-mono');
    const leftPad = Math.max(76, Math.ceil(ctx.measureText(fmtBytes(maxY)).width) + 16);
    const pad = { top: 14, right: 16, bottom: 28, left: leftPad };
    const plotW = width - pad.left - pad.right;
    const plotH = height - pad.top - pad.bottom;
    const baseY = pad.top + plotH;

    const colDown = cssVar('--down');
    const colDownFill = cssVar('--down-soft');
    const colUp = cssVar('--up');
    const colUpFill = cssVar('--up-soft');
    const colGrid = cssVar('--chart-grid');
    const colAxis = cssVar('--chart-axis');
    const colText = cssVar('--text-muted');

    const xFor = (i) => pts.length === 1 ? pad.left + plotW / 2 : pad.left + (i / (pts.length - 1)) * plotW;
    const yFor = (val) => baseY - (val / maxY) * plotH;

    function render(hoverIdx) {
      ctx.clearRect(0, 0, width, height);
      ctx.font = '11px ' + cssVar('--font-mono');
      ctx.textBaseline = 'middle';

      for (let step = 0; step <= 4; step++) {
        const frac = step / 4;
        const y = baseY - frac * plotH;
        ctx.strokeStyle = step === 0 ? cssVar('--border-strong') : colGrid;
        ctx.lineWidth = 1;
        ctx.beginPath();
        ctx.moveTo(pad.left, y);
        ctx.lineTo(width - pad.right, y);
        ctx.stroke();

        ctx.fillStyle = colText;
        ctx.textAlign = 'right';
        ctx.fillText(step === 0 ? '0 B' : fmtBytes(frac * maxY), pad.left - 8, y);
      }

      if (mode === 'stacked') {
        // Bottom stacked area: Cumulative Download
        ctx.beginPath();
        ctx.moveTo(xFor(0), baseY);
        pts.forEach((p, i) => ctx.lineTo(xFor(i), yFor(p.cum_down_bytes || 0)));
        ctx.lineTo(xFor(pts.length - 1), baseY);
        ctx.closePath();
        ctx.fillStyle = colDownFill;
        ctx.fill();

        // Top stacked band: Cumulative Upload on top of Download
        ctx.beginPath();
        pts.forEach((p, i) => {
          const y = yFor((p.cum_down_bytes || 0) + (p.cum_up_bytes || 0));
          if (i === 0) ctx.moveTo(xFor(i), y);
          else ctx.lineTo(xFor(i), y);
        });
        for (let i = pts.length - 1; i >= 0; i--) {
          ctx.lineTo(xFor(i), yFor(pts[i].cum_down_bytes || 0));
        }
        ctx.closePath();
        ctx.fillStyle = colUpFill;
        ctx.fill();

        // Download boundary stroke
        ctx.beginPath();
        pts.forEach((p, i) => {
          const y = yFor(p.cum_down_bytes || 0);
          if (i === 0) ctx.moveTo(xFor(i), y);
          else ctx.lineTo(xFor(i), y);
        });
        ctx.strokeStyle = colDown;
        ctx.lineWidth = 1.8;
        ctx.stroke();

        // Combined top stroke
        ctx.beginPath();
        pts.forEach((p, i) => {
          const y = yFor(p.cum_total_bytes || 0);
          if (i === 0) ctx.moveTo(xFor(i), y);
          else ctx.lineTo(xFor(i), y);
        });
        ctx.strokeStyle = colUp;
        ctx.lineWidth = 2;
        ctx.stroke();
      } else if (mode === 'top_assets') {
        topAssets.forEach((s, si) => {
          const col = COMPARE_PALETTE[si % COMPARE_PALETTE.length];
          ctx.beginPath();
          pts.forEach((_, i) => {
            const y = yFor(topSeriesVal(s, i));
            if (i === 0) ctx.moveTo(xFor(i), y);
            else ctx.lineTo(xFor(i), y);
          });
          ctx.strokeStyle = col;
          ctx.lineWidth = 2;
          ctx.stroke();
        });
      } else {
        // Curves mode: Cumulative Download, Cumulative Upload, and dashed Combined Total
        ctx.beginPath();
        ctx.moveTo(xFor(0), baseY);
        pts.forEach((p, i) => ctx.lineTo(xFor(i), yFor(p.cum_down_bytes || 0)));
        ctx.lineTo(xFor(pts.length - 1), baseY);
        ctx.closePath();
        ctx.fillStyle = colDownFill;
        ctx.fill();

        ctx.beginPath();
        pts.forEach((p, i) => {
          const y = yFor(p.cum_down_bytes || 0);
          if (i === 0) ctx.moveTo(xFor(i), y);
          else ctx.lineTo(xFor(i), y);
        });
        ctx.strokeStyle = colDown;
        ctx.lineWidth = 2;
        ctx.stroke();

        ctx.beginPath();
        ctx.moveTo(xFor(0), baseY);
        pts.forEach((p, i) => ctx.lineTo(xFor(i), yFor(p.cum_up_bytes || 0)));
        ctx.lineTo(xFor(pts.length - 1), baseY);
        ctx.closePath();
        ctx.fillStyle = colUpFill;
        ctx.fill();

        ctx.beginPath();
        pts.forEach((p, i) => {
          const y = yFor(p.cum_up_bytes || 0);
          if (i === 0) ctx.moveTo(xFor(i), y);
          else ctx.lineTo(xFor(i), y);
        });
        ctx.strokeStyle = colUp;
        ctx.lineWidth = 2;
        ctx.stroke();

        // Combined Total dashed guide
        ctx.save();
        ctx.setLineDash([4, 4]);
        ctx.beginPath();
        pts.forEach((p, i) => {
          const y = yFor(p.cum_total_bytes || 0);
          if (i === 0) ctx.moveTo(xFor(i), y);
          else ctx.lineTo(xFor(i), y);
        });
        ctx.strokeStyle = colText;
        ctx.lineWidth = 1.5;
        ctx.stroke();
        ctx.restore();
      }

      if (hoverIdx >= 0 && hoverIdx < pts.length) {
        const x = xFor(hoverIdx);
        ctx.strokeStyle = colAxis;
        ctx.setLineDash([3, 3]);
        ctx.beginPath();
        ctx.moveTo(x, pad.top);
        ctx.lineTo(x, baseY);
        ctx.stroke();
        ctx.setLineDash([]);

        if (mode === 'top_assets') {
          topAssets.forEach((s, si) => {
            drawDot(ctx, x, yFor(topSeriesVal(s, hoverIdx)), COMPARE_PALETTE[si % COMPARE_PALETTE.length]);
          });
        } else {
          const p = pts[hoverIdx];
          drawDot(ctx, x, yFor(p.cum_down_bytes || 0), colDown);
          drawDot(ctx, x, yFor(mode === 'stacked' ? (p.cum_total_bytes || 0) : (p.cum_up_bytes || 0)), colUp);
        }
      }

      ctx.fillStyle = colText;
      ctx.textAlign = 'center';
      ctx.textBaseline = 'top';
      const labelCount = Math.min(6, pts.length);
      for (let k = 0; k < labelCount; k++) {
        const idx = Math.round((k / Math.max(1, labelCount - 1)) * (pts.length - 1));
        ctx.fillText(fmtTimeShort(pts[idx].ts, state.cumRange), xFor(idx), baseY + 8);
      }
    }

    render(-1);

    canvas.onmousemove = (ev) => {
      const r = canvas.getBoundingClientRect();
      const mx = ev.clientX - r.left;
      const idx = Math.max(0, Math.min(pts.length - 1, Math.round(((mx - pad.left) / plotW) * (pts.length - 1))));
      render(idx);

      const p = pts[idx];
      if (mode === 'top_assets') {
        const rows = topAssets.map((s, si) => `
          <div class="tt-row">
            <span class="tt-label"><i class="swatch" style="background:${COMPARE_PALETTE[si % COMPARE_PALETTE.length]}"></i>${esc(s.display_name)}</span>
            <strong class="mono">${fmtBytes(topSeriesVal(s, idx))}</strong>
          </div>
        `).join('');
        tooltipEl.innerHTML = `<div class="tt-time mono">${fmtTimeFull(p.ts)}</div>${rows}`;
      } else {
        tooltipEl.innerHTML = `
          <div class="tt-time mono">${fmtTimeFull(p.ts)}</div>
          <div class="tt-row">
            <span class="tt-label"><i class="swatch swatch-down"></i>Cum. Download</span>
            <strong class="mono text-down">${fmtBytes(p.cum_down_bytes)}</strong>
          </div>
          <div class="tt-row">
            <span class="tt-label"><i class="swatch swatch-up"></i>Cum. Upload</span>
            <strong class="mono text-up">${fmtBytes(p.cum_up_bytes)}</strong>
          </div>
          <div class="tt-row">
            <span class="tt-label">Cum. Total</span>
            <strong class="mono">${fmtBytes(p.cum_total_bytes)}</strong>
          </div>
          <div class="tt-row" style="margin-top:5px;padding-top:4px;border-top:1px solid var(--border)">
            <span class="tt-label">Added in bucket</span>
            <span class="mono">+${fmtBytes(p.inet_down_bytes)} ↓ / +${fmtBytes(p.inet_up_bytes)} ↑</span>
          </div>
        `;
      }
      tooltipEl.classList.remove('hidden');
      const tx = Math.min(r.width - tooltipEl.offsetWidth - 12, Math.max(12, mx + 14));
      tooltipEl.style.left = `${tx}px`;
      tooltipEl.style.top = '12px';
    };

    canvas.onmouseleave = () => {
      render(-1);
      tooltipEl.classList.add('hidden');
    };
  }

  function drawIntervalBarsChart(data) {
    const canvas = document.getElementById('cum-bars-canvas');
    const tooltipEl = document.getElementById('cum-bars-tooltip');
    if (!canvas || !data || !data.points || !data.points.length) return;

    const pts = data.points;
    const dpr = window.devicePixelRatio || 1;
    const rect = canvas.getBoundingClientRect();
    const width = Math.max(300, Math.floor(rect.width));
    const height = Number(canvas.getAttribute('height')) || 165;
    canvas.width = width * dpr;
    canvas.height = height * dpr;

    const ctx = canvas.getContext('2d');
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);

    let maxBar = 1024;
    pts.forEach((p) => {
      const tot = (p.inet_down_bytes || 0) + (p.inet_up_bytes || 0);
      if (tot > maxBar) maxBar = tot;
    });
    maxBar *= 1.12;

    ctx.font = '11px ' + cssVar('--font-mono');
    const leftPad = Math.max(76, Math.ceil(ctx.measureText(fmtBytes(maxBar)).width) + 16);
    const pad = { top: 12, right: 16, bottom: 26, left: leftPad };
    const plotW = width - pad.left - pad.right;
    const plotH = height - pad.top - pad.bottom;
    const baseY = pad.top + plotH;

    const colDown = cssVar('--down');
    const colUp = cssVar('--up');
    const colGrid = cssVar('--chart-grid');
    const colText = cssVar('--text-muted');
    const slotW = plotW / Math.max(1, pts.length);
    const barW = Math.max(2, Math.min(18, slotW * 0.72));

    function render(hoverIdx) {
      ctx.clearRect(0, 0, width, height);
      ctx.font = '11px ' + cssVar('--font-mono');
      ctx.textBaseline = 'middle';

      for (let step = 0; step <= 3; step++) {
        const frac = step / 3;
        const y = baseY - frac * plotH;
        ctx.strokeStyle = step === 0 ? cssVar('--border-strong') : colGrid;
        ctx.beginPath();
        ctx.moveTo(pad.left, y);
        ctx.lineTo(width - pad.right, y);
        ctx.stroke();

        ctx.fillStyle = colText;
        ctx.textAlign = 'right';
        ctx.fillText(step === 0 ? '0 B' : fmtBytes(frac * maxBar), pad.left - 8, y);
      }

      pts.forEach((p, i) => {
        const cx = pad.left + (i + 0.5) * slotW;
        const x = cx - barW / 2;
        const dH = ((p.inet_down_bytes || 0) / maxBar) * plotH;
        const uH = ((p.inet_up_bytes || 0) / maxBar) * plotH;
        const isHover = i === hoverIdx;

        if (isHover) {
          ctx.fillStyle = cssVar('--surface-hover');
          ctx.fillRect(pad.left + i * slotW, pad.top, slotW, plotH);
        }

        ctx.globalAlpha = hoverIdx >= 0 && !isHover ? 0.55 : 0.92;
        if (dH > 0) {
          ctx.fillStyle = colDown;
          ctx.fillRect(x, baseY - dH, barW, dH);
        }
        if (uH > 0) {
          ctx.fillStyle = colUp;
          ctx.fillRect(x, baseY - dH - uH, barW, uH);
        }
        ctx.globalAlpha = 1;
      });

      ctx.fillStyle = colText;
      ctx.textAlign = 'center';
      ctx.textBaseline = 'top';
      const labelCount = Math.min(6, pts.length);
      for (let k = 0; k < labelCount; k++) {
        const idx = Math.round((k / Math.max(1, labelCount - 1)) * (pts.length - 1));
        ctx.fillText(fmtTimeShort(pts[idx].ts, state.cumRange), pad.left + (idx + 0.5) * slotW, baseY + 7);
      }
    }

    render(-1);

    canvas.onmousemove = (ev) => {
      const r = canvas.getBoundingClientRect();
      const mx = ev.clientX - r.left;
      const idx = Math.max(0, Math.min(pts.length - 1, Math.floor((mx - pad.left) / slotW)));
      render(idx);

      const p = pts[idx];
      tooltipEl.innerHTML = `
        <div class="tt-time mono">${fmtTimeFull(p.ts)} (${fmtDuration(p.bucket_sec)})</div>
        <div class="tt-row">
          <span class="tt-label"><i class="swatch swatch-down"></i>Interval Download</span>
          <strong class="mono text-down">${fmtBytes(p.inet_down_bytes)}</strong>
        </div>
        <div class="tt-row">
          <span class="tt-label"><i class="swatch swatch-up"></i>Interval Upload</span>
          <strong class="mono text-up">${fmtBytes(p.inet_up_bytes)}</strong>
        </div>
        <div class="tt-row">
          <span class="tt-label">Running Total</span>
          <span class="mono">${fmtBytes(p.cum_total_bytes)}</span>
        </div>
      `;
      tooltipEl.classList.remove('hidden');
      const tx = Math.min(r.width - tooltipEl.offsetWidth - 12, Math.max(12, mx + 14));
      tooltipEl.style.left = `${tx}px`;
      tooltipEl.style.top = '10px';
    };

    canvas.onmouseleave = () => {
      render(-1);
      tooltipEl.classList.add('hidden');
    };
  }

  function drawAssetCumulativeChart(canvas, tooltipEl, trace, rangeLabel) {
    if (!canvas || !trace || !trace.points || !trace.points.length) return;
    const pts = trace.points;
    const dpr = window.devicePixelRatio || 1;
    const rect = canvas.getBoundingClientRect();
    const width = Math.max(300, Math.floor(rect.width));
    const height = Number(canvas.getAttribute('height')) || 220;
    canvas.width = width * dpr;
    canvas.height = height * dpr;

    const ctx = canvas.getContext('2d');
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);

    const lastPt = pts[pts.length - 1];
    const maxY = Math.max(1024, lastPt.cum_total_bytes || 0) * 1.1;

    ctx.font = '11px ' + cssVar('--font-mono');
    const leftPad = Math.max(76, Math.ceil(ctx.measureText(fmtBytes(maxY)).width) + 16);
    const pad = { top: 14, right: 16, bottom: 26, left: leftPad };
    const plotW = width - pad.left - pad.right;
    const plotH = height - pad.top - pad.bottom;
    const baseY = pad.top + plotH;

    const colDown = cssVar('--down');
    const colDownFill = cssVar('--down-soft');
    const colUp = cssVar('--up');
    const colUpFill = cssVar('--up-soft');
    const colGrid = cssVar('--chart-grid');
    const colAxis = cssVar('--chart-axis');
    const colText = cssVar('--text-muted');

    const xFor = (i) => pts.length === 1 ? pad.left + plotW / 2 : pad.left + (i / (pts.length - 1)) * plotW;
    const yFor = (val) => baseY - (val / maxY) * plotH;

    function render(hoverIdx) {
      ctx.clearRect(0, 0, width, height);
      ctx.font = '11px ' + cssVar('--font-mono');
      ctx.textBaseline = 'middle';

      for (let step = 0; step <= 4; step++) {
        const frac = step / 4;
        const y = baseY - frac * plotH;
        ctx.strokeStyle = step === 0 ? cssVar('--border-strong') : colGrid;
        ctx.beginPath();
        ctx.moveTo(pad.left, y);
        ctx.lineTo(width - pad.right, y);
        ctx.stroke();

        ctx.fillStyle = colText;
        ctx.textAlign = 'right';
        ctx.fillText(step === 0 ? '0 B' : fmtBytes(frac * maxY), pad.left - 8, y);
      }

      // Download cumulative curve
      ctx.beginPath();
      ctx.moveTo(xFor(0), baseY);
      pts.forEach((p, i) => ctx.lineTo(xFor(i), yFor(p.cum_down_bytes || 0)));
      ctx.lineTo(xFor(pts.length - 1), baseY);
      ctx.closePath();
      ctx.fillStyle = colDownFill;
      ctx.fill();

      ctx.beginPath();
      pts.forEach((p, i) => {
        const y = yFor(p.cum_down_bytes || 0);
        if (i === 0) ctx.moveTo(xFor(i), y);
        else ctx.lineTo(xFor(i), y);
      });
      ctx.strokeStyle = colDown;
      ctx.lineWidth = 2;
      ctx.stroke();

      // Upload cumulative curve
      ctx.beginPath();
      ctx.moveTo(xFor(0), baseY);
      pts.forEach((p, i) => ctx.lineTo(xFor(i), yFor(p.cum_up_bytes || 0)));
      ctx.lineTo(xFor(pts.length - 1), baseY);
      ctx.closePath();
      ctx.fillStyle = colUpFill;
      ctx.fill();

      ctx.beginPath();
      pts.forEach((p, i) => {
        const y = yFor(p.cum_up_bytes || 0);
        if (i === 0) ctx.moveTo(xFor(i), y);
        else ctx.lineTo(xFor(i), y);
      });
      ctx.strokeStyle = colUp;
      ctx.lineWidth = 2;
      ctx.stroke();

      // Combined total dashed guide
      ctx.save();
      ctx.setLineDash([4, 4]);
      ctx.beginPath();
      pts.forEach((p, i) => {
        const y = yFor(p.cum_total_bytes || 0);
        if (i === 0) ctx.moveTo(xFor(i), y);
        else ctx.lineTo(xFor(i), y);
      });
      ctx.strokeStyle = colText;
      ctx.lineWidth = 1.4;
      ctx.stroke();
      ctx.restore();

      if (hoverIdx >= 0 && hoverIdx < pts.length) {
        const x = xFor(hoverIdx);
        const p = pts[hoverIdx];
        ctx.strokeStyle = colAxis;
        ctx.setLineDash([3, 3]);
        ctx.beginPath();
        ctx.moveTo(x, pad.top);
        ctx.lineTo(x, baseY);
        ctx.stroke();
        ctx.setLineDash([]);

        drawDot(ctx, x, yFor(p.cum_down_bytes || 0), colDown);
        drawDot(ctx, x, yFor(p.cum_up_bytes || 0), colUp);
      }

      ctx.fillStyle = colText;
      ctx.textAlign = 'center';
      ctx.textBaseline = 'top';
      const labelCount = Math.min(6, pts.length);
      for (let k = 0; k < labelCount; k++) {
        const idx = Math.round((k / Math.max(1, labelCount - 1)) * (pts.length - 1));
        ctx.fillText(fmtTimeShort(pts[idx].ts, rangeLabel), xFor(idx), baseY + 7);
      }
    }

    render(-1);

    canvas.onmousemove = (ev) => {
      const r = canvas.getBoundingClientRect();
      const mx = ev.clientX - r.left;
      const idx = Math.max(0, Math.min(pts.length - 1, Math.round(((mx - pad.left) / plotW) * (pts.length - 1))));
      render(idx);

      const p = pts[idx];
      tooltipEl.innerHTML = `
        <div class="tt-time mono">${fmtTimeFull(p.ts)}</div>
        <div class="tt-row">
          <span class="tt-label"><i class="swatch swatch-down"></i>Cum. Download</span>
          <strong class="mono text-down">${fmtBytes(p.cum_down_bytes)}</strong>
        </div>
        <div class="tt-row">
          <span class="tt-label"><i class="swatch swatch-up"></i>Cum. Upload</span>
          <strong class="mono text-up">${fmtBytes(p.cum_up_bytes)}</strong>
        </div>
        <div class="tt-row">
          <span class="tt-label">Cum. Total</span>
          <strong class="mono">${fmtBytes(p.cum_total_bytes)}</strong>
        </div>
      `;
      tooltipEl.classList.remove('hidden');
      const tx = Math.min(r.width - tooltipEl.offsetWidth - 12, Math.max(12, mx + 14));
      tooltipEl.style.left = `${tx}px`;
      tooltipEl.style.top = '10px';
    };

    canvas.onmouseleave = () => {
      render(-1);
      tooltipEl.classList.add('hidden');
    };
  }

  function renderDrawerChart() {
    if (!state.drawerTrace) return;
    if (state.drawerMode === 'cumulative') {
      drawAssetCumulativeChart(
        document.getElementById('asset-trace-canvas'),
        document.getElementById('asset-chart-tooltip'),
        state.drawerTrace,
        state.drawerRange
      );
    } else {
      drawDualTraceChart(
        document.getElementById('asset-trace-canvas'),
        document.getElementById('asset-chart-tooltip'),
        state.drawerTrace,
        state.chartMode,
        state.drawerRange
      );
    }
  }

  // ---------- Asset Historical Trace Drawer ----------
  async function openAssetDrawer(assetId, preferredMode) {
    state.selectedAssetId = assetId;
    state.drawerRange = state.activeView === 'cumulative' ? state.cumRange : state.range;
    state.drawerMode = preferredMode || (state.activeView === 'cumulative' ? 'cumulative' : 'rate');
    syncSegButtons(document.getElementById('drawer-range-group'), 'range', state.drawerRange);
    syncSegButtons(document.getElementById('drawer-mode-group'), 'dmode', state.drawerMode);

    document.getElementById('drawer-backdrop').classList.remove('hidden');
    document.getElementById('asset-drawer').classList.remove('hidden');
    await refreshDrawer(true);
  }

  function closeAssetDrawer() {
    state.selectedAssetId = null;
    document.getElementById('drawer-backdrop').classList.add('hidden');
    document.getElementById('asset-drawer').classList.add('hidden');
    if (state.activeView === 'cumulative' && state.cumData) {
      renderCumulativeTable(state.cumData.assets || []);
    } else {
      renderAssetsTable(state.assets);
    }
  }

  async function refreshDrawer(updateInputs) {
    if (!state.selectedAssetId) return;
    try {
      const encId = encodeURIComponent(state.selectedAssetId);
      const data = await apiGet(`/api/assets/${encId}?range=${encodeURIComponent(state.drawerRange)}`);
      const a = data.asset;
      const tr = data.trace;
      const eps = data.endpoints || [];
      state.drawerTrace = tr;

      document.getElementById('drawer-title').textContent = a.display_name;
      const vb = document.getElementById('drawer-vlan-badge');
      vb.innerHTML = `<span class="vlan-dot" style="background:${esc(a.vlan_color || '#475569')}"></span> ${a.vlan_id === 0 ? 'Native' : 'VLAN ' + a.vlan_id} · ${esc(a.vlan_name)}`;
      document.getElementById('drawer-identity').textContent =
        [a.ip, a.mac, a.vendor, a.hostname].filter(Boolean).join('  ·  ');

      if (updateInputs) {
        document.getElementById('input-custom-name').value = a.custom_name || '';
        document.getElementById('input-notes').value = a.notes || '';
      }

      document.getElementById('d-down-total').textContent = fmtBytes(tr.total_down_bytes);
      document.getElementById('d-down-peak').textContent = `Peak ${fmtRate(tr.peak_down_bps)}`;
      document.getElementById('d-up-total').textContent = fmtBytes(tr.total_up_bytes);
      document.getElementById('d-up-peak').textContent = `Peak ${fmtRate(tr.peak_up_bps)}`;
      document.getElementById('d-live-rate').textContent = fmtRate(a.total_rate_bps);
      document.getElementById('d-live-split').innerHTML =
        `<span class="text-down">↓ ${fmtRate(a.down_rate_bps)}</span><br><span class="text-up">↑ ${fmtRate(a.up_rate_bps)}</span>`;
      document.getElementById('d-lan-total').textContent = fmtBytes(tr.total_lan_bytes);
      document.getElementById('d-first-seen').textContent = `First ${fmtTimeFull(a.first_seen)}`;

      document.getElementById('btn-export-csv').href = `/api/assets/${encId}/export?range=${encodeURIComponent(state.drawerRange)}&format=csv`;
      document.getElementById('btn-export-json').href = `/api/assets/${encId}/export?range=${encodeURIComponent(state.drawerRange)}&format=json`;

      renderDrawerChart();

      const epBody = document.getElementById('drawer-endpoints-tbody');
      if (!eps.length) {
        epBody.innerHTML = '<tr><td colspan="5" class="empty-cell">No remote endpoints recorded yet.</td></tr>';
      } else {
        epBody.innerHTML = eps.map((ep) => `
          <tr>
            <td>
              <div style="font-weight:600">${esc(ep.remote_host || ep.remote_ip)}</div>
              ${ep.remote_host ? `<div class="device-sub mono">${esc(ep.remote_ip)}</div>` : ''}
            </td>
            <td class="mono">${esc(ep.service)}</td>
            <td class="num mono text-down">${fmtBytes(ep.down_bytes)}</td>
            <td class="num mono text-up">${fmtBytes(ep.up_bytes)}</td>
            <td class="num mono"><strong>${fmtBytes(ep.total_bytes)}</strong></td>
          </tr>
        `).join('');
      }
    } catch (err) {
      console.error('Asset detail load failed:', err);
    }
  }

  // ---------- Settings & VLAN Manager Modal ----------
  async function openSettingsModal() {
    document.getElementById('settings-modal').classList.remove('hidden');
    try {
      const [status, vlansResp] = await Promise.all([
        apiGet('/api/status'),
        apiGet(`/api/vlans?range=${encodeURIComponent(state.range)}`),
      ]);
      const cap = status.capture || {};
      const grid = document.getElementById('system-status-grid');
      const items = [
        ['Capture Mode', cap.mode || '—'],
        ['Interfaces', (cap.interfaces || []).join(', ') || '—'],
        ['Packets Parsed', `${(cap.packets_parsed || 0).toLocaleString()} (${(cap.vlan_tagged_packets || 0).toLocaleString()} VLAN-tagged)`],
        ['Database', `${status.db_path} (${fmtBytes(status.db_size_bytes)})`],
        ['Identity Mode', `${status.identity_mode} (promisc=${status.promiscuous})`],
        ['Retention', `${status.raw_retention_hours}h raw / ${status.rollup_retention_days}d 5m-rollup`],
      ];
      grid.innerHTML = items.map(([k, v]) => `
        <div class="status-item"><dt>${esc(k)}</dt><dd>${esc(v)}</dd></div>
      `).join('');

      const list = document.getElementById('vlan-editor-list');
      list.innerHTML = (vlansResp.vlans || []).map((v) => `
        <div class="vlan-edit-row" data-vid="${v.vlan_id}">
          <span class="mono" style="font-weight:600">${v.vlan_id === 0 ? 'Native' : 'VLAN ' + v.vlan_id}</span>
          <input type="text" class="ve-name" value="${esc(v.name)}">
          <input type="color" class="ve-color" value="${esc(v.color || '#0284c7')}">
          <button type="button" class="btn btn-subtle btn-sm ve-save">Save</button>
        </div>
      `).join('');

      list.querySelectorAll('.ve-save').forEach((btn) => {
        btn.addEventListener('click', async () => {
          const row = btn.closest('.vlan-edit-row');
          const vid = row.getAttribute('data-vid');
          const name = row.querySelector('.ve-name').value.trim();
          const color = row.querySelector('.ve-color').value;
          await fetch(`/api/vlans/${vid}`, {
            method: 'PUT',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ name, color }),
          });
          btn.textContent = 'Saved';
          setTimeout(() => { btn.textContent = 'Save'; }, 1200);
          refreshAll();
        });
      });
    } catch (err) {
      console.error('Status load failed:', err);
    }
  }

  // ---------- SSE Live Stream ----------
  function connectSSE() {
    if (state.sse) {
      state.sse.close();
      state.sse = null;
    }
    if (!state.liveEnabled) return;

    const es = new EventSource('/api/stream');
    state.sse = es;
    es.addEventListener('tick', (ev) => {
      if (!state.liveEnabled) return;
      try {
        const tick = JSON.parse(ev.data);
        let dBps = tick.total_down_bps || 0;
        let uBps = tick.total_up_bps || 0;
        if (state.vlan !== 'all' && tick.vlan_rates) {
          const vr = tick.vlan_rates[String(state.vlan)];
          dBps = vr ? vr[0] : 0;
          uBps = vr ? vr[1] : 0;
        }
        document.getElementById('kpi-down-rate').textContent = fmtRate(dBps);
        document.getElementById('kpi-up-rate').textContent = fmtRate(uBps);
      } catch (_) {}
    });
  }

  // ---------- Event Wiring ----------
  function syncSegButtons(container, attr, value) {
    container.querySelectorAll('.seg-btn').forEach((b) => {
      b.classList.toggle('active', b.getAttribute(`data-${attr}`) === value);
    });
  }

  function switchView(view, updateHash = true) {
    const next = view === 'cumulative' ? 'cumulative' : 'realtime';
    state.activeView = next;

    document.querySelectorAll('#view-nav .nav-tab').forEach((btn) => {
      btn.classList.toggle('active', btn.getAttribute('data-view') === next);
    });
    document.getElementById('view-realtime').classList.toggle('hidden', next !== 'realtime');
    document.getElementById('view-cumulative').classList.toggle('hidden', next !== 'cumulative');

    // Sync topbar range selector to active view's range
    const activeRange = next === 'cumulative' ? state.cumRange : state.range;
    syncSegButtons(document.getElementById('global-range-group'), 'range', activeRange);

    if (updateHash) {
      const targetHash = next === 'cumulative' ? '#/cumulative' : '#/realtime';
      if (window.location.hash !== targetHash) {
        history.replaceState(null, '', targetHash);
      }
    }
    refreshAll();
  }

  function redrawAllVisibleCharts() {
    if (state.activeView === 'cumulative' && state.cumData) {
      drawCumulativeMainChart(state.cumData);
      drawIntervalBarsChart(state.cumData);
      renderCumulativeTable(state.cumData.assets || []);
    } else {
      if (state.mainTrace) {
        drawDualTraceChart(
          document.getElementById('main-trace-canvas'),
          document.getElementById('main-chart-tooltip'),
          state.mainTrace,
          state.chartMode,
          state.range
        );
      }
      if (state.compareSeries.length) drawCompareChart(state.compareSeries);
      renderAssetsTable(state.assets);
    }
    renderDrawerChart();
  }

  function initEvents() {
    // Primary view navigation (Realtime / Cumulative)
    document.getElementById('view-nav').addEventListener('click', (e) => {
      const btn = e.target.closest('.nav-tab');
      if (!btn) return;
      switchView(btn.getAttribute('data-view'), true);
    });

    window.addEventListener('hashchange', () => {
      const v = window.location.hash === '#/cumulative' ? 'cumulative' : 'realtime';
      if (v !== state.activeView) switchView(v, false);
    });

    // Global range buttons
    document.getElementById('global-range-group').addEventListener('click', (e) => {
      const btn = e.target.closest('.seg-btn');
      if (!btn) return;
      const chosen = btn.getAttribute('data-range');
      if (state.activeView === 'cumulative') {
        state.cumRange = chosen;
      } else {
        state.range = chosen;
      }
      syncSegButtons(document.getElementById('global-range-group'), 'range', chosen);
      refreshAll();
    });

    // Realtime chart layout mode
    document.getElementById('chart-mode-group').addEventListener('click', (e) => {
      const btn = e.target.closest('.seg-btn');
      if (!btn) return;
      state.chartMode = btn.getAttribute('data-mode');
      syncSegButtons(document.getElementById('chart-mode-group'), 'mode', state.chartMode);
      if (state.mainTrace) {
        drawDualTraceChart(
          document.getElementById('main-trace-canvas'),
          document.getElementById('main-chart-tooltip'),
          state.mainTrace,
          state.chartMode,
          state.range
        );
      }
      renderDrawerChart();
    });

    // Cumulative chart mode (Curves / Stacked / Top Assets)
    document.getElementById('cum-mode-group').addEventListener('click', (e) => {
      const btn = e.target.closest('.seg-btn');
      if (!btn) return;
      state.cumChartMode = btn.getAttribute('data-cmode');
      syncSegButtons(document.getElementById('cum-mode-group'), 'cmode', state.cumChartMode);
      if (state.cumData) {
        renderCumulativeLegend(state.cumData);
        drawCumulativeMainChart(state.cumData);
      }
    });

    // Cumulative top-assets metric (Total / Down / Up)
    document.getElementById('cum-top-metric-group').addEventListener('click', (e) => {
      const btn = e.target.closest('.seg-btn');
      if (!btn) return;
      state.cumTopMetric = btn.getAttribute('data-tmetric');
      syncSegButtons(document.getElementById('cum-top-metric-group'), 'tmetric', state.cumTopMetric);
      refreshCumulative();
    });

    // Drawer chart mode (Rate / Cumulative)
    document.getElementById('drawer-mode-group').addEventListener('click', (e) => {
      const btn = e.target.closest('.seg-btn');
      if (!btn) return;
      state.drawerMode = btn.getAttribute('data-dmode');
      syncSegButtons(document.getElementById('drawer-mode-group'), 'dmode', state.drawerMode);
      renderDrawerChart();
    });

    // Drawer range buttons
    document.getElementById('drawer-range-group').addEventListener('click', (e) => {
      const btn = e.target.closest('.seg-btn');
      if (!btn) return;
      state.drawerRange = btn.getAttribute('data-range');
      syncSegButtons(document.getElementById('drawer-range-group'), 'range', state.drawerRange);
      refreshDrawer(false);
    });

    // Compare metric buttons
    document.getElementById('compare-metric-group').addEventListener('click', (e) => {
      const btn = e.target.closest('.seg-btn');
      if (!btn) return;
      state.compareMetric = btn.getAttribute('data-metric');
      syncSegButtons(document.getElementById('compare-metric-group'), 'metric', state.compareMetric);
      drawCompareChart(state.compareSeries);
    });

    document.getElementById('btn-clear-compare').addEventListener('click', () => {
      state.pinnedIds.clear();
      updateCompareVisibility();
      renderAssetsTable(state.assets);
    });

    // Realtime table sorting
    document.querySelectorAll('#asset-table th.sortable').forEach((th) => {
      th.addEventListener('click', () => {
        const key = th.getAttribute('data-sort');
        if (state.sortBy === key) {
          state.sortDir = state.sortDir === 'desc' ? 'asc' : 'desc';
        } else {
          state.sortBy = key;
          state.sortDir = (key === 'name' || key === 'vlan') ? 'asc' : 'desc';
        }
        document.querySelectorAll('#asset-table th.sortable').forEach((el) => {
          el.classList.remove('active-sort');
          el.querySelector('.sort-arrow').textContent = '';
        });
        th.classList.add('active-sort');
        th.querySelector('.sort-arrow').textContent = state.sortDir === 'desc' ? '▼' : '▲';
        refreshAll();
      });
    });

    // Cumulative table sorting
    document.querySelectorAll('#cum-asset-table th.sortable').forEach((th) => {
      th.addEventListener('click', () => {
        const key = th.getAttribute('data-csort');
        if (state.cumSortBy === key) {
          state.cumSortDir = state.cumSortDir === 'desc' ? 'asc' : 'desc';
        } else {
          state.cumSortBy = key;
          state.cumSortDir = (key === 'name' || key === 'vlan') ? 'asc' : 'desc';
        }
        document.querySelectorAll('#cum-asset-table th.sortable').forEach((el) => {
          el.classList.remove('active-sort');
          el.querySelector('.sort-arrow').textContent = '';
        });
        th.classList.add('active-sort');
        th.querySelector('.sort-arrow').textContent = state.cumSortDir === 'desc' ? '▼' : '▲';
        refreshCumulative();
      });
    });

    // Search & Filters (Realtime)
    let searchTimer = null;
    document.getElementById('asset-search').addEventListener('input', (e) => {
      state.search = e.target.value;
      clearTimeout(searchTimer);
      searchTimer = setTimeout(refreshAll, 160);
    });

    // Search & Filters (Cumulative)
    let cumSearchTimer = null;
    document.getElementById('cum-asset-search').addEventListener('input', (e) => {
      state.cumSearch = e.target.value;
      clearTimeout(cumSearchTimer);
      cumSearchTimer = setTimeout(refreshCumulative, 160);
    });

    document.getElementById('filter-vlan').addEventListener('change', (e) => {
      state.vlan = e.target.value;
      document.getElementById('cum-filter-vlan').value = state.vlan;
      refreshAll();
    });

    document.getElementById('cum-filter-vlan').addEventListener('change', (e) => {
      state.vlan = e.target.value;
      document.getElementById('filter-vlan').value = state.vlan;
      refreshAll();
    });

    document.getElementById('clear-vlan-filter').addEventListener('click', () => {
      state.vlan = 'all';
      document.getElementById('filter-vlan').value = 'all';
      document.getElementById('cum-filter-vlan').value = 'all';
      refreshAll();
    });

    document.getElementById('filter-activity').addEventListener('change', (e) => {
      state.activity = e.target.value;
      refreshAll();
    });

    // Live toggle
    document.getElementById('btn-live-toggle').addEventListener('click', () => {
      state.liveEnabled = !state.liveEnabled;
      document.getElementById('live-dot').classList.toggle('paused', !state.liveEnabled);
      document.getElementById('live-label').textContent = state.liveEnabled ? 'Live' : 'Paused';
      if (state.liveEnabled) {
        connectSSE();
        refreshAll();
      } else if (state.sse) {
        state.sse.close();
        state.sse = null;
      }
    });

    // Theme toggle
    const savedTheme = localStorage.getItem('netload-theme') || 'light';
    document.documentElement.setAttribute('data-theme', savedTheme);
    document.getElementById('btn-theme').addEventListener('click', () => {
      const next = document.documentElement.getAttribute('data-theme') === 'dark' ? 'light' : 'dark';
      document.documentElement.setAttribute('data-theme', next);
      localStorage.setItem('netload-theme', next);
      redrawAllVisibleCharts();
    });

    // Drawer close & save metadata
    document.getElementById('btn-close-drawer').addEventListener('click', closeAssetDrawer);
    document.getElementById('drawer-backdrop').addEventListener('click', closeAssetDrawer);
    document.getElementById('asset-meta-form').addEventListener('submit', async (e) => {
      e.preventDefault();
      if (!state.selectedAssetId) return;
      const custom_name = document.getElementById('input-custom-name').value.trim();
      const notes = document.getElementById('input-notes').value.trim();
      const btn = document.getElementById('btn-save-meta');
      await fetch(`/api/assets/${encodeURIComponent(state.selectedAssetId)}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ custom_name, notes }),
      });
      btn.textContent = 'Saved';
      setTimeout(() => { btn.textContent = 'Save'; }, 1200);
      await refreshAll();
    });

    // Settings modal
    document.getElementById('btn-settings').addEventListener('click', openSettingsModal);
    document.getElementById('btn-close-settings').addEventListener('click', () => {
      document.getElementById('settings-modal').classList.add('hidden');
    });
    document.getElementById('settings-modal').addEventListener('click', (e) => {
      if (e.target.id === 'settings-modal') {
        document.getElementById('settings-modal').classList.add('hidden');
      }
    });
    document.getElementById('add-vlan-form').addEventListener('submit', async (e) => {
      e.preventDefault();
      const vid = Number(document.getElementById('new-vlan-id').value);
      const name = document.getElementById('new-vlan-name').value.trim();
      const color = document.getElementById('new-vlan-color').value;
      if (!Number.isInteger(vid) || vid < 0 || vid > 4095 || !name) return;
      await fetch(`/api/vlans/${vid}`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name, color }),
      });
      document.getElementById('new-vlan-id').value = '';
      document.getElementById('new-vlan-name').value = '';
      await openSettingsModal();
      await refreshAll();
    });

    // Keyboard Escape closes overlays
    document.addEventListener('keydown', (e) => {
      if (e.key === 'Escape') {
        closeAssetDrawer();
        document.getElementById('settings-modal').classList.add('hidden');
      }
    });

    // Redraw canvases cleanly on window resize
    let resizeTimer = null;
    window.addEventListener('resize', () => {
      clearTimeout(resizeTimer);
      resizeTimer = setTimeout(redrawAllVisibleCharts, 120);
    });
  }

  // ---------- Boot ----------
  initEvents();
  const initialView = window.location.hash === '#/cumulative' ? 'cumulative' : 'realtime';
  switchView(initialView, false);
  connectSSE();
  state.refreshTimer = setInterval(() => {
    if (state.liveEnabled) refreshAll();
  }, 5000);
})();
