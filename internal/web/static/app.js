(() => {
  'use strict';

  const state = {
    range: '1h',
    vlan: 'all',
    search: '',
    activity: 'all',
    sortBy: 'total_bytes',
    sortDir: 'desc',
    chartMode: 'mirrored', // 'mirrored' | 'overlay'
    liveEnabled: true,
    assets: [],
    vlans: [],
    mainTrace: null,
    selectedAssetId: null,
    drawerRange: '1h',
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
    if (range === '7d' || range === '30d') {
      return d.toLocaleDateString([], { month: 'short', day: 'numeric' }) + ' ' +
        d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', hour12: false });
    }
    return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', hour12: false });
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

  // ---------- Asset Historical Trace Drawer ----------
  async function openAssetDrawer(assetId) {
    state.selectedAssetId = assetId;
    state.drawerRange = state.range;
    syncSegButtons(document.getElementById('drawer-range-group'), 'range', state.drawerRange);

    document.getElementById('drawer-backdrop').classList.remove('hidden');
    document.getElementById('asset-drawer').classList.remove('hidden');
    await refreshDrawer(true);
  }

  function closeAssetDrawer() {
    state.selectedAssetId = null;
    document.getElementById('drawer-backdrop').classList.add('hidden');
    document.getElementById('asset-drawer').classList.add('hidden');
    renderAssetsTable(state.assets);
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

      drawDualTraceChart(
        document.getElementById('asset-trace-canvas'),
        document.getElementById('asset-chart-tooltip'),
        tr,
        state.chartMode,
        state.drawerRange
      );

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

  function initEvents() {
    // Global range buttons
    document.getElementById('global-range-group').addEventListener('click', (e) => {
      const btn = e.target.closest('.seg-btn');
      if (!btn) return;
      state.range = btn.getAttribute('data-range');
      syncSegButtons(document.getElementById('global-range-group'), 'range', state.range);
      refreshAll();
    });

    // Chart layout mode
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
      if (state.drawerTrace) {
        drawDualTraceChart(
          document.getElementById('asset-trace-canvas'),
          document.getElementById('asset-chart-tooltip'),
          state.drawerTrace,
          state.chartMode,
          state.drawerRange
        );
      }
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

    // Table sorting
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

    // Search & Filters
    let searchTimer = null;
    document.getElementById('asset-search').addEventListener('input', (e) => {
      state.search = e.target.value;
      clearTimeout(searchTimer);
      searchTimer = setTimeout(refreshAll, 160);
    });

    document.getElementById('filter-vlan').addEventListener('change', (e) => {
      state.vlan = e.target.value;
      refreshAll();
    });

    document.getElementById('clear-vlan-filter').addEventListener('click', () => {
      state.vlan = 'all';
      document.getElementById('filter-vlan').value = 'all';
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
      if (state.mainTrace) {
        drawDualTraceChart(
          document.getElementById('main-trace-canvas'),
          document.getElementById('main-chart-tooltip'),
          state.mainTrace,
          state.chartMode,
          state.range
        );
      }
      if (state.drawerTrace) {
        drawDualTraceChart(
          document.getElementById('asset-trace-canvas'),
          document.getElementById('asset-chart-tooltip'),
          state.drawerTrace,
          state.chartMode,
          state.drawerRange
        );
      }
      if (state.compareSeries.length) drawCompareChart(state.compareSeries);
      renderAssetsTable(state.assets);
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
      resizeTimer = setTimeout(() => {
        if (state.mainTrace) {
          drawDualTraceChart(
            document.getElementById('main-trace-canvas'),
            document.getElementById('main-chart-tooltip'),
            state.mainTrace,
            state.chartMode,
            state.range
          );
        }
        if (state.drawerTrace) {
          drawDualTraceChart(
            document.getElementById('asset-trace-canvas'),
            document.getElementById('asset-chart-tooltip'),
            state.drawerTrace,
            state.chartMode,
            state.drawerRange
          );
        }
        if (state.compareSeries.length) drawCompareChart(state.compareSeries);
      }, 120);
    });
  }

  // ---------- Boot ----------
  initEvents();
  refreshAll();
  connectSSE();
  state.refreshTimer = setInterval(() => {
    if (state.liveEnabled) refreshAll();
  }, 5000);
})();
