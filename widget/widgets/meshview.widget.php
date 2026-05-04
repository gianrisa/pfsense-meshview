<?php
/*
 * meshview.widget.php  (v0.3 redesign)
 *
 * pfSense dashboard widget for pfsense-meshview.
 *
 * Layout (top → bottom):
 *   1. Status strip   — devices, sources active, new today, stale
 *   2. Search + role/vendor dropdowns
 *   3. Source filter pills
 *   4. ASCII topology view (honest, source-tagged)
 *   5. Collapsible device rows  (click + to expand inline evidence)
 *
 * Backend endpoints used:
 *   GET /api/devices              list + summary
 *   GET /api/devices/<ip>         detail incl. evidence trail
 */

require_once("guiconfig.inc");
require_once("/usr/local/www/widgets/include/meshview.inc");

if (isset($_POST['widgetkey']) || isset($_GET['widgetkey'])) {
    $rwidgetkey = $_POST['widgetkey'] ?? $_GET['widgetkey'];
    if (is_valid_widgetkey($rwidgetkey, $user_settings, __FILE__)) {
        $widgetkey = $rwidgetkey;
    } else {
        print gettext("Invalid Widget Key");
        exit;
    }
}
if (empty($widgetkey)) {
    $widgetkey = 'meshview-0';
}
if (!is_array($user_settings['widgets'][$widgetkey])) {
    $user_settings['widgets'][$widgetkey] = array();
}
$mv =& $user_settings['widgets'][$widgetkey];

$defaults = array(
    'filter'       => '',
    'vendor'       => 'all',
    'role'         => 'all',
    'source'       => 'all',
    'hide_stale'   => '1',
    'show_topo'    => '1',
    'poll_secs'    => '15',
);
foreach ($defaults as $k => $v) {
    if (!isset($mv[$k])) $mv[$k] = $v;
}

if (($_POST['mvaction'] ?? '') === 'save') {
    $mv['filter']     = trim((string)($_POST['filter']     ?? ''));
    $mv['hide_stale'] = ($_POST['hide_stale'] ?? '0') === '1' ? '1' : '0';
    $mv['show_topo']  = ($_POST['show_topo']  ?? '0') === '1' ? '1' : '0';
    $poll = (int)($_POST['poll_secs'] ?? 15);
    if ($poll < 5)   $poll = 5;
    if ($poll > 300) $poll = 300;
    $mv['poll_secs'] = (string)$poll;
    save_widget_settings($_SESSION['Username'], $user_settings['widgets'],
                         gettext("Updated meshview widget settings"));
    header("Location: /index.php");
    exit;
}

// ---- Daemon config (JSON editor in wrench panel) ----
$daemon_conf_path = '/usr/local/etc/meshview/meshview.conf';
$daemon_conf_raw  = '';
$daemon_conf_err  = '';
$daemon_conf_ok   = '';

if (($_POST['mvaction'] ?? '') === 'save_daemon') {
    $json_raw = $_POST['daemon_conf'] ?? '';
    // Validate JSON before writing.
    $parsed = json_decode($json_raw);
    if ($parsed === null && json_last_error() !== JSON_ERROR_NONE) {
        $daemon_conf_err = 'Invalid JSON: ' . json_last_error_msg();
        $daemon_conf_raw = $json_raw; // preserve what they typed
    } else {
        // Pretty-print for readability.
        $pretty = json_encode($parsed, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES);
        if (file_put_contents($daemon_conf_path, $pretty . "\n") !== false) {
            // Restart the daemon to pick up the new config.
            exec('/usr/local/etc/rc.d/meshview restart 2>&1', $restart_out, $restart_rc);
            if ($restart_rc !== 0) {
                // Belt-and-braces: try harder.
                exec('killall meshview 2>/dev/null; sleep 1; /usr/local/etc/rc.d/meshview start 2>&1',
                     $restart_out, $restart_rc);
            }
            $daemon_conf_ok = 'Config saved and daemon restarted.';
            $daemon_conf_raw = $pretty;
        } else {
            $daemon_conf_err = 'Failed to write ' . $daemon_conf_path;
            $daemon_conf_raw = $json_raw;
        }
    }
}

// Load current daemon config for the textarea.
if (empty($daemon_conf_raw) && file_exists($daemon_conf_path)) {
    $daemon_conf_raw = file_get_contents($daemon_conf_path);
    // Re-format for consistency.
    $parsed = json_decode($daemon_conf_raw);
    if ($parsed !== null) {
        $daemon_conf_raw = json_encode($parsed, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES);
    }
}

$cfg_filter      = htmlspecialchars($mv['filter'], ENT_QUOTES);
$cfg_hide_stale  = $mv['hide_stale']  === '1' ? 'checked' : '';
$cfg_show_topo   = $mv['show_topo']   === '1' ? 'checked' : '';
$cfg_poll_secs   = (int)$mv['poll_secs'];

$panel_footer_id = 'widget-' . $widgetkey . '_panel-footer';
$body_dom_id     = 'mv-' . preg_replace('/[^A-Za-z0-9_-]/', '', $widgetkey);
$proxy_url       = '/widgets/widgets/meshview_proxy.php';
?>

<style>
.mv-wrap { font-size: 12px; padding: 10px 12px; color: #ddd; }
.mv-stat-strip { display: grid; grid-template-columns: repeat(4, 1fr);
                 gap: 6px; margin-bottom: 10px; }
.mv-stat { background: #2a2a2a; border-radius: 4px; padding: 6px 8px;
           cursor: pointer; border-left: 2px solid #4a90e2;
           transition: background 0.15s; }
.mv-stat:hover { background: #333; }
.mv-stat .num   { font-size: 16px; font-weight: 500; color: #fff; line-height: 1.1; }
.mv-stat .lbl   { font-size: 10px; color: #888; margin-top: 2px; }
.mv-stat.active { background: #383838; }

.mv-toolbar { display: flex; gap: 6px; margin-bottom: 8px; align-items: center; }
.mv-toolbar input, .mv-toolbar select {
    background: #2a2a2a; border: 1px solid #3a3a3a; color: #ddd;
    padding: 4px 6px; border-radius: 3px; font-size: 11px; height: 26px;
    box-sizing: border-box;
}
.mv-toolbar input { flex: 1; padding: 4px 8px; }

.mv-source-pills { display: flex; flex-wrap: wrap; gap: 4px;
                   padding-bottom: 8px; margin-bottom: 10px;
                   border-bottom: 1px solid #2a2a2a; align-items: center; }
.mv-source-pills .lbl { font-size: 10px; color: #666; margin-right: 2px;
                        padding-top: 2px; }
.mv-pill { padding: 2px 8px; border-radius: 9px; font-size: 10px;
           cursor: pointer; user-select: none; opacity: 0.55;
           transition: opacity 0.15s; }
.mv-pill:hover, .mv-pill.active { opacity: 1; }
.mv-pill.ssdp  { background: #5c4a14; color: #fff176; }
.mv-pill.mdns  { background: #3a1444; color: #ce93d8; }
.mv-pill.lldp  { background: #0f3a4a; color: #80deea; }
.mv-pill.tr064 { background: #143a1c; color: #a5d6a7; }
.mv-pill.dhcp  { background: #4a3014; color: #ffcc80; }
.mv-pill.snmp  { background: #1a3a3a; color: #80cbc4; }

.mv-section-hdr { font-size: 10px; color: #888; text-transform: uppercase;
                  letter-spacing: 0.5px; margin-bottom: 4px;
                  display: flex; justify-content: space-between; align-items: baseline; }
.mv-section-hdr .note { text-transform: none; letter-spacing: 0;
                        color: #555; font-style: italic; }

.mv-topo { background: #0c0c0c; border: 1px solid #222; border-radius: 4px;
           padding: 10px; margin-bottom: 14px;
           font-family: ui-monospace, "SF Mono", Menlo, Consolas, monospace;
           font-size: 10px; line-height: 1.55; color: #aaa;
           white-space: pre; overflow-x: auto; }

.mv-cards { display: flex; flex-direction: column; gap: 4px; margin-bottom: 8px; }

.mv-card { background: #232323; border: 1px solid #333;
           border-left-width: 3px; border-radius: 3px; }
.mv-card.open { background: #1f1f1f; }
.mv-card.is-new { border-color: #ef4444; border-left-color: #ef4444; }
.mv-card .head { display: flex; align-items: center;
                 padding: 7px 9px; cursor: pointer; gap: 8px; }
.mv-card.is-new .head { background: #2a1818; }
.mv-card .head:hover { background: #2a2a2a; }
.mv-card.open .head:hover { background: #232323; }
.mv-card .toggle { font-size: 14px; color: #888; width: 12px;
                   text-align: center; user-select: none;
                   transition: transform 0.15s; }
.mv-card.open .toggle { transform: rotate(45deg); color: #fff; }
.mv-card.is-new .toggle { color: #ef4444; }
.mv-card .dot { width: 6px; height: 6px; border-radius: 50%; flex-shrink: 0; }
.mv-card .name { font-size: 11px; color: #fff; font-weight: 500;
                 white-space: nowrap; }
.mv-card .new-badge { background: #ef4444; color: #fff; font-size: 8px;
                      padding: 1px 4px; border-radius: 3px; }
.mv-card .meta { font-size: 10px; color: #888; flex: 1;
                 overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.mv-card .ip   { font-family: ui-monospace, monospace; font-size: 10px;
                 color: #666; }
.mv-card .cov  { font-size: 9px; color: #555; min-width: 32px; }
.mv-card .age  { font-size: 10px; color: #888; min-width: 28px; text-align: right; }

.mv-detail { border-top: 1px solid #2a2a2a; padding: 10px;
             background: #181818; display: none; }
.mv-card.open .mv-detail { display: block; }

.mv-fields { display: grid; grid-template-columns: 70px 1fr 70px;
             gap: 4px 10px; font-size: 10px; margin-bottom: 10px; }
.mv-fields .k { color: #888; }
.mv-fields .v { color: #ddd; }
.mv-fields .v.mono { font-family: ui-monospace, monospace; }
.mv-fields .v.missing { color: #555; font-style: italic; }
.mv-fields .src { font-size: 9px; text-align: right; }

.mv-evlog { font-family: ui-monospace, monospace; font-size: 10px;
            line-height: 1.6; color: #aaa;
            max-height: 110px; overflow-y: auto;
            padding-right: 4px; }
.mv-evlog .ts { color: #555; margin-right: 4px; }
.mv-evlog .src-tag { padding: 0 4px; border-radius: 2px; margin-right: 4px;
                     font-size: 9px; }
.mv-evlog .src-tag.ssdp  { background: #5c4a14; color: #fff176; }
.mv-evlog .src-tag.mdns  { background: #3a1444; color: #ce93d8; }
.mv-evlog .src-tag.lldp  { background: #0f3a4a; color: #80deea; }
.mv-evlog .src-tag.tr064 { background: #143a1c; color: #a5d6a7; }
.mv-evlog .src-tag.dhcp  { background: #4a3014; color: #ffcc80; }
.mv-evlog .src-tag.snmp  { background: #1a3a3a; color: #80cbc4; }

.mv-detail-actions { margin-top: 8px; padding-top: 8px;
                     border-top: 1px solid #2a2a2a;
                     font-size: 10px; display: flex;
                     justify-content: space-between; }
.mv-detail-actions a { color: #80deea; text-decoration: none; cursor: pointer; }
.mv-detail-actions a:hover { color: #b3edf5; }

.mv-empty { color: #888; font-style: italic; padding: 12px;
            text-align: center; }
.mv-error { color: #ff6b6b; font-style: italic; padding: 8px; }

/* Config panel — same pattern as v0.2 */
.panel-footer.collapse .form-horizontal { max-width: 100%; overflow: hidden; }
.panel-footer.collapse .form-horizontal .form-group {
    margin-left: 0; margin-right: 0; margin-bottom: 12px; }
.panel-footer.collapse .form-horizontal .col-sm-3,
.panel-footer.collapse .form-horizontal .col-sm-9,
.panel-footer.collapse .form-horizontal .col-sm-offset-3 {
    width: 100%; margin-left: 0; padding-left: 0; padding-right: 0; float: none; }
.panel-footer.collapse .form-horizontal .control-label {
    text-align: left; font-size: 11px; font-weight: 600;
    color: #aaa; padding-bottom: 4px; padding-top: 0; }
.panel-footer.collapse .form-horizontal .help-block {
    font-size: 10px; margin-top: 2px; margin-bottom: 0; color: #888; }
.panel-footer.collapse .form-horizontal .checkbox-inline {
    font-size: 11px; padding-left: 18px; margin-right: 12px; margin-left: 0; }
</style>

<!-- Wrench-toggled config panel -->
<div id="<?= htmlspecialchars($panel_footer_id) ?>"
     class="panel-footer collapse"
     style="margin-top: 12px; padding: 14px 16px;
            background: #1a1a1a; border-top: 1px solid #333;
            border-radius: 0 0 4px 4px;
            box-sizing: border-box; max-width: 100%;">
    <form action="/widgets/widgets/meshview.widget.php" method="post"
          class="form-horizontal" style="margin: 0;">
        <input type="hidden" name="widgetkey" value="<?= htmlspecialchars($widgetkey, ENT_QUOTES) ?>">
        <input type="hidden" name="mvaction"  value="save">

        <div class="form-group">
            <label class="col-sm-3 control-label">Display</label>
            <div class="col-sm-9">
                <label class="checkbox-inline">
                    <input type="checkbox" name="hide_stale" value="1" <?= $cfg_hide_stale ?>>
                    Hide stale (&gt;30min)
                </label>
                <label class="checkbox-inline">
                    <input type="checkbox" name="show_topo"  value="1" <?= $cfg_show_topo ?>>
                    Show topology
                </label>
            </div>
        </div>

        <div class="form-group">
            <label class="col-sm-3 control-label">Refresh</label>
            <div class="col-sm-9">
                <input type="number" name="poll_secs" value="<?= $cfg_poll_secs ?>"
                       min="5" max="300" class="form-control input-sm"
                       style="max-width: 120px; display: inline-block;">
                <span class="help-block" style="display: inline-block; margin-left: 8px;">
                    seconds (5–300)
                </span>
            </div>
        </div>

        <div class="form-group">
            <div class="col-sm-offset-3 col-sm-9">
                <button type="submit" class="btn btn-primary btn-sm">
                    <i class="fa fa-save"></i> Save
                </button>
            </div>
        </div>
    </form>

    <hr style="border-color: #444; margin: 14px 0;">

    <form action="/widgets/widgets/meshview.widget.php" method="post" style="margin: 0;">
        <input type="hidden" name="widgetkey" value="<?= htmlspecialchars($widgetkey, ENT_QUOTES) ?>">
        <input type="hidden" name="mvaction"  value="save_daemon">

        <div class="form-group">
            <label class="control-label" style="font-size: 11px; font-weight: 600; color: #aaa; margin-bottom: 6px;">
                Daemon Configuration
                <span style="font-weight: 400; color: #666;"> — <?= htmlspecialchars($daemon_conf_path) ?></span>
            </label>
            <?php if ($daemon_conf_err): ?>
                <div style="background: #3a1a1a; border: 1px solid #ef4444; border-radius: 3px;
                            padding: 6px 10px; margin-bottom: 8px; font-size: 11px; color: #ef9a9a;">
                    <?= htmlspecialchars($daemon_conf_err) ?>
                </div>
            <?php endif; ?>
            <?php if ($daemon_conf_ok): ?>
                <div style="background: #1a3a1c; border: 1px solid #4ade80; border-radius: 3px;
                            padding: 6px 10px; margin-bottom: 8px; font-size: 11px; color: #a5d6a7;">
                    <?= htmlspecialchars($daemon_conf_ok) ?>
                </div>
            <?php endif; ?>
            <textarea name="daemon_conf"
                      style="width: 100%; height: 320px; background: #111; color: #ccc;
                             border: 1px solid #3a3a3a; border-radius: 3px;
                             font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
                             font-size: 11px; line-height: 1.5; padding: 8px; resize: vertical;
                             tab-size: 2; box-sizing: border-box;"
                      spellcheck="false"><?= htmlspecialchars($daemon_conf_raw) ?></textarea>
            <span class="help-block" style="font-size: 10px; margin-top: 4px; color: #888;">
                Edit the JSON config. Save validates JSON syntax, writes to disk, and restarts the daemon.
            </span>
        </div>

        <div class="form-group">
            <button type="submit" class="btn btn-warning btn-sm">
                <i class="fa fa-save"></i> Save Config &amp; Restart Daemon
            </button>
        </div>
    </form>
</div>

<!-- Widget body -->
<div class="mv-wrap" id="<?= htmlspecialchars($body_dom_id) ?>"
     data-poll-secs="<?= $cfg_poll_secs ?>"
     data-hide-stale="<?= $cfg_hide_stale ? '1' : '0' ?>"
     data-show-topo="<?= $cfg_show_topo ? '1' : '0' ?>">

    <div class="mv-stat-strip"></div>

    <div class="mv-toolbar">
        <input type="text" class="mv-search" placeholder="Search ip / host / mac / vendor…">
        <select class="mv-vendor-sel"><option value="all">All vendors</option></select>
        <select class="mv-role-sel"><option value="all">All roles</option></select>
    </div>

    <div class="mv-source-pills">
        <span class="lbl">filter sources:</span>
    </div>

    <div class="mv-topo-section">
        <div class="mv-section-hdr">
            <span>Topology</span>
            <span class="note">honest view — what we know, source-tagged</span>
        </div>
        <div class="mv-topo">loading…</div>
    </div>

    <div class="mv-section-hdr mv-dev-toggle" style="cursor: pointer; user-select: none;">
        <span><span class="mv-dev-arrow">▼</span> <span class="mv-devhdr">Devices</span></span>
        <span class="note">click to collapse</span>
    </div>

    <div class="mv-cards">
        <div class="mv-empty">Loading…</div>
    </div>

</div>

<script>
(function() {
    function revealWrench() {
        var p = document.getElementById('widget-<?= htmlspecialchars($widgetkey, ENT_QUOTES) ?>');
        if (!p) return;
        p.querySelectorAll('a.config').forEach(function(a) {
            a.classList.remove('hidden');
        });
    }
    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', revealWrench);
    } else {
        revealWrench();
    }

    var root = document.getElementById(<?= json_encode($body_dom_id) ?>);
    if (!root) return;

    var endpoint = <?= json_encode($proxy_url) ?>;
    var pollMs   = parseInt(root.dataset.pollSecs, 10) * 1000 || 15000;
    var SOURCES  = ['ssdp', 'mdns', 'lldp', 'tr064', 'dhcp', 'snmp'];
    var STALE_MS = 30 * 60 * 1000;
    // NEW threshold is 1 hour, not 24h. The store currently lives in
    // memory and resets first_seen on every daemon restart, so a 24h
    // window flags every device as NEW after a deploy. 1h gives a
    // realistic "just appeared" window. (Permanent fix = persist the
    // store to disk so first_seen survives restarts; deferred to v0.4.)
    var NEW_MS   = 60 * 60 * 1000;

    var settings = {
        hideStale: root.dataset.hideStale === '1',
        showTopo:  root.dataset.showTopo  === '1',
        search:    '',
        vendor:    'all',
        role:      'all',
        sourceFilter: 'all',  // 'all' | one of SOURCES
        statTile:  null,      // null | 'new' | 'stale'
    };

    var state = {
        devices: [],
        openIPs: new Set(),
        evidenceCache: {},  // ip → array of evidence entries
    };

    /* ---------- helpers ---------- */

    function fmtAge(ts) {
        if (!ts) return '—';
        var s = Math.max(0, Math.round((Date.now() - new Date(ts).getTime())/1000));
        if (s < 60)   return s + 's';
        if (s < 3600) return Math.round(s/60) + 'm';
        if (s < 86400) return Math.round(s/3600) + 'h';
        return Math.round(s/86400) + 'd';
    }

    function fmtTime(ts) {
        if (!ts) return '';
        var d = new Date(ts);
        return ('0'+d.getHours()).slice(-2) + ':' +
               ('0'+d.getMinutes()).slice(-2) + ':' +
               ('0'+d.getSeconds()).slice(-2);
    }

    function isStale(d)  { return Date.now() - new Date(d.last_seen).getTime() > STALE_MS; }
    function isNew(d)    { return Date.now() - new Date(d.first_seen).getTime() < NEW_MS; }

    function dotColor(d) {
        if (isStale(d)) return '#f59e0b';
        if (Date.now() - new Date(d.last_seen).getTime() > 5*60*1000) return '#facc15';
        return '#4ade80';
    }

    function roleAccent(role) {
        switch (role) {
            case 'gateway':   return '#a5d6a7';
            case 'repeater':  return '#fff176';
            case 'powerline': return '#80deea';
            case 'speaker':   return '#ce93d8';
            case 'media':     return '#ef9a9a';
            case 'switch':
            case 'router':    return '#80deea';
            case 'ap':        return '#ffcc80';
            case 'printer':   return '#a5d6a7';
            case 'iot':       return '#f4c0d1';
            case 'nas':       return '#80cbc4';
            default:          return '#555';
        }
    }

    function ipSortKey(ip) {
        var p = (ip || '').split('.').map(Number);
        return ((p[0]||0) << 24) | ((p[1]||0) << 16) | ((p[2]||0) << 8) | (p[3]||0);
    }

    function coverageDots(d) {
        return SOURCES.map(function(s) {
            return (d.sources && d.sources[s]) ? '●' : '○';
        }).join('');
    }

    function vendorOf(d) { return d.vendor || ''; }
    function roleOf(d)   { return d.role   || ''; }

    /* ---------- data ---------- */

    function fetchList() {
        return fetch(endpoint + '?path=/api/devices', { credentials: 'same-origin' })
            .then(function(r) { if (!r.ok) throw new Error('HTTP '+r.status); return r.json(); });
    }

    function fetchDetail(ip) {
        return fetch(endpoint + '?path=/api/devices/' + encodeURIComponent(ip),
                     { credentials: 'same-origin' })
            .then(function(r) { if (!r.ok) throw new Error('HTTP '+r.status); return r.json(); });
    }

    /* ---------- rendering ---------- */

    function renderStats() {
        var d = state.devices;
        var counts = { devices: d.length, sources: 0, new: 0, stale: 0 };
        var sourcesActive = {};
        d.forEach(function(x) {
            if (isNew(x))   counts.new++;
            if (isStale(x)) counts.stale++;
            if (x.sources) Object.keys(x.sources).forEach(function(s) { sourcesActive[s] = true; });
        });
        counts.sources = Object.keys(sourcesActive).length;

        var strip = root.querySelector('.mv-stat-strip');
        strip.innerHTML = '';

        function tile(num, lbl, accent, key) {
            var el = document.createElement('div');
            el.className = 'mv-stat' + (settings.statTile === key ? ' active' : '');
            el.style.borderLeftColor = accent;
            el.innerHTML = '<div class="num">' + num + '</div>' +
                           '<div class="lbl">' + lbl + '</div>';
            el.addEventListener('click', function() {
                settings.statTile = (settings.statTile === key) ? null : key;
                rerender();
            });
            return el;
        }

        strip.appendChild(tile(counts.devices, 'devices', '#4a90e2', null));
        strip.appendChild(tile(counts.sources + '/5', 'sources', '#80deea', null));
        strip.appendChild(tile(counts.new,    'new today', '#a5d6a7', 'new'));
        strip.appendChild(tile(counts.stale,  'stale',     '#555',    'stale'));
    }

    function renderDropdowns() {
        var d = state.devices;
        var vendors = new Set(), roles = new Set();
        d.forEach(function(x) {
            if (x.vendor) vendors.add(x.vendor);
            if (x.role)   roles.add(x.role);
        });

        function fillSelect(sel, values, key) {
            var current = settings[key];
            sel.innerHTML = '<option value="all">All ' + key + 's</option>';
            Array.from(values).sort().forEach(function(v) {
                var o = document.createElement('option');
                o.value = v; o.textContent = v;
                if (v === current) o.selected = true;
                sel.appendChild(o);
            });
        }
        fillSelect(root.querySelector('.mv-vendor-sel'), vendors, 'vendor');
        fillSelect(root.querySelector('.mv-role-sel'),   roles,   'role');
    }

    function renderSourcePills() {
        var counts = {};
        SOURCES.forEach(function(s) { counts[s] = 0; });
        state.devices.forEach(function(d) {
            if (!d.sources) return;
            Object.keys(d.sources).forEach(function(s) {
                if (s in counts) counts[s]++;
            });
        });
        var bar = root.querySelector('.mv-source-pills');
        // remove all but the leading label
        while (bar.children.length > 1) bar.removeChild(bar.lastChild);

        SOURCES.forEach(function(s) {
            var p = document.createElement('span');
            p.className = 'mv-pill ' + s + (settings.sourceFilter === s ? ' active' : '');
            p.textContent = s + ' · ' + counts[s];
            p.addEventListener('click', function() {
                settings.sourceFilter = (settings.sourceFilter === s) ? 'all' : s;
                rerender();
            });
            bar.appendChild(p);
        });
    }

    /* Disambiguate display names for devices that share a hostname.
     * AVM ships every FRITZ!Box with the default hostname "fritz.box",
     * so a multi-FRITZ setup ends up with three rows literally called
     * "fritz.box". We dedup by appending the model when there's a
     * collision, falling back to IP as a last resort. */
    function buildDisplayNames(devices) {
        var counts = {};
        devices.forEach(function(d) {
            var name = (d.hostname || '').toLowerCase();
            if (name) counts[name] = (counts[name] || 0) + 1;
        });
        var names = {};
        devices.forEach(function(d) {
            var raw = d.hostname || d.ip;
            if (!d.hostname) { names[d.ip] = raw; return; }
            if (counts[d.hostname.toLowerCase()] > 1) {
                if (d.model)        raw = d.hostname + ' (' + d.model + ')';
                else if (d.vendor)  raw = d.hostname + ' (' + d.vendor + ' @ ' + d.ip + ')';
                else                raw = d.hostname + ' (' + d.ip + ')';
            }
            names[d.ip] = raw;
        });
        return names;
    }

    /* ASCII topology — physical truth, per-port when SNMP data available.
     *
     * Three layers of hierarchy, each using real observed data:
     *
     * 1. GATEWAYS at top (from TR-064 role=gateway), sorted so the one
     *    carrying pfSense comes first. Each gateway has its own subnet
     *    tree showing TR-064-discovered hosts.
     *
     * 2. Under pfSense: LAN bridge0 with SWITCHES shown individually.
     *    When SNMP data is available, each switch's ports are listed
     *    with the devices attached to each port. Multi-MAC ports
     *    (indicating an AP/repeater/hub downstream) are shown as groups.
     *
     * 3. Devices with no switch_port assignment go in a "wireless /
     *    unlocated" bucket at the bottom of the LAN tree.
     *
     * This gives a real "what's plugged in where" picture, not just
     * "these things exist on the same subnet."
     */
    function renderTopology() {
        var section = root.querySelector('.mv-topo-section');
        if (!settings.showTopo) { section.style.display = 'none'; return; }
        section.style.display = '';

        var topo = root.querySelector('.mv-topo');
        var d = state.devices;
        if (!d.length) { topo.textContent = '(no devices yet)'; return; }

        var displayName = buildDisplayNames(d);
        var lines = [];

        /* --- helpers --- */

        function subnetOf(ip) {
            if (!ip || typeof ip !== 'string') return 'other';
            var p = ip.split('.');
            if (p.length !== 4) return 'other';
            for (var i = 0; i < 4; i++) {
                if (isNaN(parseInt(p[i], 10))) return 'other';
            }
            return p[0] + '.' + p[1] + '.' + p[2] + '.0/24';
        }

        function srcTag(x) {
            if (!x.sources) return '';
            var best = '';
            SOURCES.forEach(function(s) {
                if (!best && x.sources[s]) best = s;
            });
            return best ? ' [' + best + ']' : '';
        }

        function nodeLabel(x) {
            var lbl = displayName[x.ip] || x.ip;
            if (x.model && lbl.indexOf(x.model) < 0) lbl += ' · ' + x.model;
            else if (x.vendor && lbl.indexOf(x.vendor) < 0) lbl += ' · ' + x.vendor;
            else if (x.role && lbl.indexOf(x.role) < 0) lbl += ' · ' + x.role;
            return lbl + srcTag(x) + '  ' + x.ip;
        }

        function shortLabel(x) {
            var lbl = displayName[x.ip] || x.ip;
            if (x.vendor && lbl.indexOf(x.vendor) < 0) lbl += ' · ' + x.vendor;
            return lbl;
        }

        /* --- bucket devices by subnet --- */

        var bySubnet = {};
        d.forEach(function(x) {
            var s = subnetOf(x.ip);
            (bySubnet[s] = bySubnet[s] || []).push(x);
        });

        /* --- identify key devices --- */

        var gateways = d.filter(function(x) { return x.role === 'gateway'; });
        var pfsenseDevs = d.filter(function(x) {
            return (x.hostname || '').toLowerCase().indexOf('pfsense') >= 0
                && x.role !== 'gateway';
        });
        // Pick the pfSense on the gateway subnet (the one that acts as router).
        var pfsense = pfsenseDevs[0] || null;

        var switches = d.filter(function(x) {
            return x.role === 'switch' || x.role === 'router' &&
                   x.sources && x.sources.lldp;
        });
        // Use switch_port to determine which switch a device is on.
        // switch_port format: "SwitchName:PortName"
        var switchNames = {};
        switches.forEach(function(sw) {
            var name = (sw.hostname || sw.ip).split('.')[0]; // "S2960L.gian.local" → "S2960L"
            switchNames[sw.ip] = name;
        });

        var gatewaySubnets = new Set(gateways.map(function(g) { return subnetOf(g.ip); }));
        var lanSubnet = null, lanCount = 0;
        Object.keys(bySubnet).forEach(function(s) {
            if (gatewaySubnets.has(s)) return;
            if (s === 'other') return;
            if (bySubnet[s].length > lanCount) {
                lanCount = bySubnet[s].length;
                lanSubnet = s;
            }
        });
        var pfSubnet = pfsense ? subnetOf(pfsense.ip) : null;

        /* --- sort gateways: the one with pfSense first --- */

        gateways.sort(function(a, b) {
            var aHasPf = subnetOf(a.ip) === pfSubnet;
            var bHasPf = subnetOf(b.ip) === pfSubnet;
            if (aHasPf && !bHasPf) return -1;
            if (bHasPf && !aHasPf) return 1;
            return ipSortKey(a.ip) - ipSortKey(b.ip);
        });

        /* --- render a group of devices as grouped-by-vendor --- */

        function appendGrouped(prefix, arr, isLast) {
            if (arr.length === 0) return;
            if (arr.length === 1) {
                lines.push(prefix + (isLast ? '└─ ' : '├─ ') + shortLabel(arr[0]) + '  ' + arr[0].ip);
                return;
            }
            var byVendor = {};
            arr.forEach(function(x) {
                var v = x.vendor || 'unknown';
                (byVendor[v] = byVendor[v] || []).push(x);
            });
            var keys = Object.keys(byVendor).sort();
            keys.forEach(function(v, i) {
                var group = byVendor[v];
                var last = isLast && (i === keys.length - 1);
                if (group.length === 1) {
                    lines.push(prefix + (last ? '└─ ' : '├─ ') + shortLabel(group[0]) + '  ' + group[0].ip);
                } else {
                    var ips = group.map(function(x) {
                        return '.' + x.ip.split('.').slice(-1)[0];
                    });
                    lines.push(prefix + (last ? '└─ ' : '├─ ') +
                               v + ' × ' + group.length + '  (' + ips.join(' ') + ')');
                }
            });
        }

        /* --- render the LAN with per-switch-port detail --- */

        function renderLAN(prefix) {
            lines.push(prefix + '│');
            lines.push(prefix + '└─ LAN bridge0  ' + lanSubnet);
            var inner = prefix + '    ';

            // Get all LAN devices.
            var lanDevices = (bySubnet[lanSubnet] || []).slice();

            // Separate switches from everything else.
            var lanSwitches = lanDevices.filter(function(x) {
                return switches.indexOf(x) >= 0;
            });
            var nonSwitch = lanDevices.filter(function(x) {
                return switches.indexOf(x) < 0;
            });

            // Group non-switch devices by their switch_port's switch name.
            // Devices without a switch_port go to "unlocated".
            var bySwitchPort = {};  // "S2960L" → { "Gi0/4" → [devices], ... }
            var unlocated = [];

            nonSwitch.forEach(function(x) {
                var sp = x.switch_port || '';
                if (!sp) { unlocated.push(x); return; }
                var parts = sp.split(':');
                var swName = parts[0] || '?';
                var port = parts[1] || '?';
                if (!bySwitchPort[swName]) bySwitchPort[swName] = {};
                if (!bySwitchPort[swName][port]) bySwitchPort[swName][port] = [];
                bySwitchPort[swName][port].push(x);
            });

            // Render each switch with its ports.
            var allItems = lanSwitches.slice(); // switches rendered first
            var hasUnlocated = unlocated.length > 0;

            lanSwitches.forEach(function(sw, si) {
                var swLabel = (sw.hostname || sw.ip).split('.')[0];
                var lastSwitch = (si === lanSwitches.length - 1) && !hasUnlocated;
                lines.push(inner + (lastSwitch ? '└─ ' : '├─ ') +
                           nodeLabel(sw));

                var ports = bySwitchPort[swLabel] || {};
                var portNames = Object.keys(ports).sort(function(a, b) {
                    // Sort Gi0/1 before Gi0/2, etc.
                    var na = parseInt(a.replace(/[^\d]/g, ''), 10) || 0;
                    var nb = parseInt(b.replace(/[^\d]/g, ''), 10) || 0;
                    return na - nb;
                });

                if (portNames.length === 0) return;

                var swIndent = inner + (lastSwitch ? '    ' : '│   ');

                // Find the uplink port (connects to the other switch).
                // An uplink port typically has many MACs and contains another switch's MAC.
                var switchMACs = new Set();
                lanSwitches.forEach(function(s) {
                    if (s.mac) switchMACs.add(s.mac.toLowerCase());
                });

                portNames.forEach(function(port, pi) {
                    var devs = ports[port];
                    var lastPort = (pi === portNames.length - 1);
                    var portPrefix = swIndent + (lastPort ? '└─ ' : '├─ ');
                    var portCont   = swIndent + (lastPort ? '    ' : '│   ');

                    // Check if this port is an uplink (has another switch's MAC).
                    var isUplink = devs.some(function(x) {
                        return x.mac && switchMACs.has(x.mac.toLowerCase());
                    });

                    if (isUplink) {
                        // Find which switch it connects to.
                        var otherSw = devs.find(function(x) {
                            return x.mac && switchMACs.has(x.mac.toLowerCase());
                        });
                        var otherName = otherSw ? (otherSw.hostname || otherSw.ip).split('.')[0] : '?';
                        lines.push(portPrefix + port + ': → ' + otherName + ' (uplink)');
                        return;
                    }

                    if (devs.length === 1) {
                        lines.push(portPrefix + port + ': ' + shortLabel(devs[0]) + '  ' + devs[0].ip);
                    } else {
                        // Multi-device port — AP or repeater downstream.
                        lines.push(portPrefix + port + ': (' + devs.length + ' devices)');
                        devs.sort(function(a, b) { return ipSortKey(a.ip) - ipSortKey(b.ip); });
                        appendGrouped(portCont, devs, true);
                    }
                });
            });

            // Unlocated devices (no switch_port — wireless or not yet mapped).
            if (unlocated.length > 0) {
                lines.push(inner + '└─ (no switch port — wireless / unlocated)');
                appendGrouped(inner + '    ', unlocated, true);
            }
        }

        /* --- build the tree --- */

        lines.push('Internet');

        if (!gateways.length) {
            Object.keys(bySubnet).sort().forEach(function(s, si, arr) {
                var pre = (si === arr.length - 1) ? '└─ ' : '├─ ';
                lines.push(pre + s);
                appendGrouped((si === arr.length - 1) ? '   ' : '│  ',
                              bySubnet[s], true);
            });
            topo.textContent = lines.join('\n');
            return;
        }

        gateways.forEach(function(gw, gi) {
            if (gi > 0) lines.push('');
            var isLast = (gi === gateways.length - 1);
            var gwPrefix = isLast ? '└─ ' : '├─ ';
            lines.push(gwPrefix + nodeLabel(gw));

            var gwSubnet = subnetOf(gw.ip);
            var gwDevices = (bySubnet[gwSubnet] || []).slice();
            var hasPfChild = pfsense && pfSubnet === gwSubnet;
            var gwSiblings = gwDevices.filter(function(x) {
                return x.ip !== gw.ip && (!hasPfChild || x.ip !== pfsense.ip);
            });

            var indent = isLast ? '   ' : '│  ';

            if (gwSiblings.length) {
                lines.push(indent + '│  on ' + gwSubnet + ' (via TR-064)');
                gwSiblings.forEach(function(x, i) {
                    var last = (i === gwSiblings.length - 1) && !hasPfChild;
                    lines.push(indent + (last ? '└─ ' : '├─ ') + nodeLabel(x));
                });
            }

            if (hasPfChild) {
                lines.push(indent + '└─ ' + nodeLabel(pfsense));
                if (lanSubnet) {
                    renderLAN(indent + '    ');
                }
            }
        });

        // Remaining subnets not covered by gateways.
        Object.keys(bySubnet).forEach(function(s) {
            if (gatewaySubnets.has(s)) return;
            if (s === lanSubnet)       return;
            if (s === 'other')         return;
            lines.push('');
            lines.push('└─ ' + s + ' (no gateway observed)');
            appendGrouped('   ', bySubnet[s], true);
        });

        // Unrouted / synthetic.
        if (bySubnet.other && bySubnet.other.length) {
            lines.push('');
            lines.push('(unrouted observations)');
            appendGrouped('   ', bySubnet.other, true);
        }

        topo.textContent = lines.join('\n');
    }


    function applyFilters(devices) {
        var q = settings.search.toLowerCase().trim();
        return devices.filter(function(d) {
            if (settings.hideStale && isStale(d)) return false;
            if (settings.statTile === 'new'   && !isNew(d))   return false;
            if (settings.statTile === 'stale' && !isStale(d)) return false;
            if (settings.vendor !== 'all' && vendorOf(d) !== settings.vendor) return false;
            if (settings.role   !== 'all' && roleOf(d)   !== settings.role)   return false;
            if (settings.sourceFilter !== 'all' &&
                !(d.sources && d.sources[settings.sourceFilter])) return false;
            if (q) {
                var blob = [d.ip, d.hostname, d.mac, d.vendor, d.model,
                            d.firmware, d.server, d.upnp_device_type]
                            .join(' ').toLowerCase();
                if (blob.indexOf(q) < 0) return false;
            }
            return true;
        });
    }

    function renderCards() {
        var area = root.querySelector('.mv-cards');
        var filtered = applyFilters(state.devices);
        filtered.sort(function(a, b) { return ipSortKey(a.ip) - ipSortKey(b.ip); });

        if (!filtered.length) {
            area.innerHTML = '<div class="mv-empty">No devices match.</div>';
            return;
        }

        // Update Devices header count.
        var hdr = root.querySelector('.mv-devhdr');
        if (hdr) hdr.textContent = 'Devices · ' + filtered.length +
            (filtered.length !== state.devices.length ? ' / ' + state.devices.length : '');

        area.innerHTML = '';
        filtered.forEach(function(d) {
            area.appendChild(buildCard(d));
        });
    }

    function buildCard(d) {
        var card = document.createElement('div');
        card.className = 'mv-card';
        if (state.openIPs.has(d.ip)) card.classList.add('open');
        if (isNew(d))                 card.classList.add('is-new');
        card.style.borderLeftColor = roleAccent(d.role);

        var head = document.createElement('div');
        head.className = 'head';

        var toggle = document.createElement('span');
        toggle.className = 'toggle';
        toggle.textContent = '+';
        head.appendChild(toggle);

        var dot = document.createElement('span');
        dot.className = 'dot';
        dot.style.background = dotColor(d);
        head.appendChild(dot);

        var name = document.createElement('span');
        name.className = 'name';
        name.textContent = d.hostname || d.ip;
        head.appendChild(name);

        if (isNew(d)) {
            var nb = document.createElement('span');
            nb.className = 'new-badge';
            nb.textContent = 'NEW';
            head.appendChild(nb);
        }

        var meta = document.createElement('span');
        meta.className = 'meta';
        var bits = [];
        if (d.vendor) bits.push(d.vendor);
        if (d.model)  bits.push(d.model);
        else if (d.role) bits.push(d.role);
        if (d.switch_port) bits.push(d.switch_port);
        meta.textContent = bits.join(' · ');
        head.appendChild(meta);

        var ip = document.createElement('span');
        ip.className = 'ip';
        ip.textContent = d.ip;
        head.appendChild(ip);

        var cov = document.createElement('span');
        cov.className = 'cov';
        cov.textContent = coverageDots(d);
        head.appendChild(cov);

        var age = document.createElement('span');
        age.className = 'age';
        age.textContent = fmtAge(d.last_seen);
        head.appendChild(age);

        head.addEventListener('click', function() { toggleCard(d, card); });
        card.appendChild(head);

        var detail = document.createElement('div');
        detail.className = 'mv-detail';
        if (state.openIPs.has(d.ip)) {
            populateDetail(detail, d);
        }
        card.appendChild(detail);

        return card;
    }

    function toggleCard(d, card) {
        if (state.openIPs.has(d.ip)) {
            state.openIPs.delete(d.ip);
            card.classList.remove('open');
        } else {
            state.openIPs.add(d.ip);
            card.classList.add('open');
            populateDetail(card.querySelector('.mv-detail'), d);
        }
    }

    function populateDetail(el, d) {
        el.innerHTML = '';

        // Field provenance grid.
        var fields = [
            ['IP',       d.ip,       'mono', sourcesFor(d, 'ip')],
            ['MAC',      d.mac || '', 'mono', d.mac ? sourcesFor(d, 'mac') : []],
            ['Hostname', d.hostname || '', '',   sourcesFor(d, 'hostname')],
            ['Vendor',   d.vendor   || '', '',   sourcesFor(d, 'vendor')],
            ['Model',    d.model    || '', '',   sourcesFor(d, 'model')],
            ['Firmware', d.firmware || '', 'mono', sourcesFor(d, 'firmware')],
            ['Role',     d.role     || '', '',   sourcesFor(d, 'role')],
            ['UUID',     d.uuid     || '', 'mono', d.uuid ? ['ssdp'] : []],
            ['Port',     d.switch_port || '', '', d.switch_port ? ['snmp'] : []],
        ];
        var grid = document.createElement('div');
        grid.className = 'mv-fields';
        fields.forEach(function(f) {
            var k = document.createElement('div'); k.className = 'k'; k.textContent = f[0];
            var v = document.createElement('div'); v.className = 'v ' + f[2];
            if (!f[1]) { v.classList.add('missing'); v.textContent = '(no source has reported one)'; }
            else { v.textContent = f[1]; }
            var s = document.createElement('div'); s.className = 'src';
            s.innerHTML = (f[3] || []).map(function(src) {
                return '<span style="color:' + sourceColor(src) + ';">' + src + '</span>';
            }).join(' ');
            grid.appendChild(k); grid.appendChild(v); grid.appendChild(s);
        });
        el.appendChild(grid);

        // Recent observations.
        var hdr = document.createElement('div');
        hdr.className = 'mv-section-hdr';
        hdr.style.marginBottom = '4px';
        hdr.innerHTML = '<span>Recent observations</span><span class="note">latest 50</span>';
        el.appendChild(hdr);

        var log = document.createElement('div');
        log.className = 'mv-evlog';
        log.innerHTML = '<div style="color:#555;">loading…</div>';
        el.appendChild(log);

        // Actions row.
        var actions = document.createElement('div');
        actions.className = 'mv-detail-actions';
        var locActions = '';
        if (d.location) {
            locActions = '<a href="' + d.location + '" target="_blank" rel="noopener">Open description ↗</a>';
        }
        actions.innerHTML = '<span>' + locActions + '</span>' +
                            '<span style="color:#555;">first seen ' +
                            fmtAge(d.first_seen) + ' ago</span>';
        el.appendChild(actions);

        // Fetch evidence.
        if (state.evidenceCache[d.ip]) {
            renderEvidence(log, state.evidenceCache[d.ip]);
        } else {
            fetchDetail(d.ip).then(function(resp) {
                state.evidenceCache[d.ip] = resp.evidence || [];
                renderEvidence(log, state.evidenceCache[d.ip]);
            }).catch(function(err) {
                log.innerHTML = '<div class="mv-error">evidence unavailable: ' + err.message + '</div>';
            });
        }
    }

    function renderEvidence(log, evidence) {
        log.innerHTML = '';
        if (!evidence || !evidence.length) {
            log.innerHTML = '<div style="color:#555;">no recent observations recorded.</div>';
            return;
        }
        // Newest first.
        evidence.slice().reverse().forEach(function(ev) {
            var line = document.createElement('div');
            line.innerHTML = '<span class="ts">' + fmtTime(ev.seen_at) + '</span>' +
                             '<span class="src-tag ' + ev.source + '">' + ev.source + '</span>' +
                             escapeHtml(ev.value || ev.field);
            log.appendChild(line);
        });
    }

    /* Source attribution heuristic. The store doesn't directly expose
       per-field provenance, but the source set on the device combined
       with which sources typically carry which field is a useful proxy.
       This matches the listeners' actual behaviour. */
    function sourcesFor(d, field) {
        if (!d.sources) return [];
        var srcs = Object.keys(d.sources);
        switch (field) {
            case 'ip':       return srcs;
            case 'mac':      return srcs.filter(function(s) {
                                return s === 'lldp' || s === 'tr064' || s === 'dhcp';
                             });
            case 'hostname': return srcs.filter(function(s) {
                                return s === 'mdns' || s === 'tr064' || s === 'dhcp' || s === 'lldp';
                             });
            case 'vendor':
            case 'model':
            case 'firmware': return srcs.filter(function(s) {
                                return s === 'ssdp' || s === 'tr064' || s === 'lldp';
                             });
            case 'role':     return srcs.filter(function(s) {
                                return s === 'ssdp' || s === 'lldp' || s === 'mdns' || s === 'tr064';
                             });
            default:         return srcs;
        }
    }

    function sourceColor(s) {
        switch (s) {
            case 'ssdp':  return '#fff176';
            case 'mdns':  return '#ce93d8';
            case 'lldp':  return '#80deea';
            case 'tr064': return '#a5d6a7';
            case 'dhcp':  return '#ffcc80';
            case 'snmp':  return '#80cbc4';
            default:      return '#888';
        }
    }

    function escapeHtml(s) {
        return String(s || '').replace(/[&<>"']/g, function(c) {
            return { '&':'&amp;', '<':'&lt;', '>':'&gt;', '"':'&quot;', "'":'&#39;' }[c];
        });
    }

    /* ---------- main loop ---------- */

    function rerender() {
        renderStats();
        renderDropdowns();
        renderSourcePills();
        renderTopology();
        renderCards();
    }

    function refresh() {
        fetchList()
            .then(function(data) {
                state.devices = data.devices || [];
                state.evidenceCache = {};   // invalidate on refresh
                rerender();
            })
            .catch(function(err) {
                root.querySelector('.mv-cards').innerHTML =
                    '<div class="mv-error">Collector unreachable: ' + err.message + '</div>';
            });
    }

    /* ---------- wire UI ---------- */

    root.querySelector('.mv-search').addEventListener('input', function(e) {
        settings.search = e.target.value;
        renderCards();
    });
    root.querySelector('.mv-vendor-sel').addEventListener('change', function(e) {
        settings.vendor = e.target.value; renderCards();
    });
    root.querySelector('.mv-role-sel').addEventListener('change', function(e) {
        settings.role = e.target.value; renderCards();
    });

    // Devices section collapse/expand.
    var devToggle = root.querySelector('.mv-dev-toggle');
    var devCards  = root.querySelector('.mv-cards');
    var devArrow  = root.querySelector('.mv-dev-arrow');
    var devNote   = devToggle.querySelector('.note');
    var devsCollapsed = false;
    devToggle.addEventListener('click', function() {
        devsCollapsed = !devsCollapsed;
        devCards.style.display = devsCollapsed ? 'none' : '';
        devArrow.textContent   = devsCollapsed ? '▶' : '▼';
        devNote.textContent    = devsCollapsed ? 'click to expand' : 'click to collapse';
    });

    refresh();
    setInterval(refresh, pollMs);
})();
</script>
