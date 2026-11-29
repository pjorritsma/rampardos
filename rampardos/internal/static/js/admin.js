// Shared helpers for the admin dashboard. Loaded on every admin page
// after jQuery and Bootstrap.

(function () {
    // Theme: the <head> snippet in base.html applies the saved theme
    // before first paint; this only keeps the toggle icon in sync.
    function syncThemeIcon() {
        var icon = document.getElementById('themeIcon');
        if (!icon) return;
        // The button shows the theme it switches to.
        var dark = document.documentElement.getAttribute('data-bs-theme') === 'dark';
        icon.className = 'fas fa-adjust';
        var btn = icon.closest('button');
        if (btn) btn.title = dark ? 'Switch to light theme' : 'Switch to dark theme';
    }

    window.toggleTheme = function () {
        var html = document.documentElement;
        var dark = html.getAttribute('data-bs-theme') !== 'dark';
        html.setAttribute('data-bs-theme', dark ? 'dark' : 'light');
        try { localStorage.setItem('theme', dark ? 'dark' : 'light'); } catch (e) { /* storage blocked */ }
        syncThemeIcon();
        // Ace editors listen for this to switch their theme.
        window.dispatchEvent(new CustomEvent('themeChanged', { detail: { dark: dark } }));
    };

    // Server-wide debug logging (Settings menu).
    window.updateDebugState = function (enabled) {
        var state = document.getElementById('debugState');
        if (state) {
            state.textContent = enabled ? 'On' : 'Off';
            state.className = 'badge ms-2 ' + (enabled ? 'text-bg-warning' : 'text-bg-secondary');
        }
        var dot = document.getElementById('debugDot');
        if (dot) dot.classList.toggle('d-none', !enabled);
    };

    window.toggleDebug = function () {
        $.ajax({
            type: 'POST',
            url: '/admin/api/settings/debug/toggle',
            success: function (response) {
                updateDebugState(response.enabled);
                showToast('Debug logging ' + (response.enabled ? 'enabled' : 'disabled') + ' for the whole server', 'info');
            },
            error: function () {
                showToast('Failed to toggle debug logging', 'danger');
            }
        });
    };

    window.escapeHtml = function (s) {
        return String(s).replace(/[&<>"']/g, function (c) {
            return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
        });
    };

    // Error text from a failed $.ajax / fetch-style xhr.
    window.xhrError = function (xhr, fallback) {
        if (xhr && xhr.responseJSON && xhr.responseJSON.reason) return xhr.responseJSON.reason;
        if (xhr && xhr.responseText) return xhr.responseText;
        return fallback || 'Request failed';
    };

    window.showToast = function (message, type) {
        var toastEl = document.getElementById('global-toast');
        toastEl.querySelector('.toast-body').textContent = message;
        toastEl.classList.remove('text-bg-success', 'text-bg-danger', 'text-bg-warning', 'text-bg-info');
        toastEl.classList.add('text-bg-' + (type || 'danger'));
        bootstrap.Toast.getOrCreateInstance(toastEl, { delay: type === 'success' || type === 'info' ? 3000 : 6000 }).show();
    };

    // showConfirm(message, callback) or showConfirm({title, message,
    // confirmLabel, danger}, callback).
    var confirmCallback = null;
    window.showConfirm = function (opts, callback) {
        if (typeof opts === 'string') opts = { message: opts };
        var danger = opts.danger !== false;
        confirmCallback = callback;
        document.getElementById('confirm-title').textContent = opts.title || 'Confirm';
        document.getElementById('confirm-message').textContent = opts.message || '';
        var btn = document.getElementById('confirm-yes');
        btn.textContent = opts.confirmLabel || 'Confirm';
        btn.className = 'btn ' + (danger ? 'btn-danger' : 'btn-primary');
        bootstrap.Modal.getOrCreateInstance(document.getElementById('confirm-modal')).show();
    };

    window.confirmYes = function () {
        bootstrap.Modal.getInstance(document.getElementById('confirm-modal')).hide();
        var cb = confirmCallback;
        confirmCallback = null;
        if (cb) cb();
    };

    // Common DataTables setup: search + sort, paging only when needed.
    window.initDataTable = function (selector, options) {
        return $(selector).DataTable($.extend({
            ordering: true,
            paging: true,
            pageLength: 20,
            autoWidth: false,
            lengthChange: false,
            language: { search: '', searchPlaceholder: 'Search…', emptyTable: 'Nothing here yet', zeroRecords: 'No matches' },
            drawCallback: function () {
                var wrapper = $(this).closest('.dt-container');
                var singlePage = this.api().page.info().pages <= 1;
                // Hide the whole footer row (info + paging) on a single page.
                wrapper.find('.dt-paging, .dt-info').closest('.row').toggle(!singlePage);
            }
        }, options || {}));
    };

    // Button busy state: setBusy(btn, true, 'Deleting…') / setBusy(btn, false).
    window.setBusy = function (btn, busy, label) {
        var $btn = $(btn);
        if (busy) {
            if (!$btn.data('idle-html')) $btn.data('idle-html', $btn.html());
            $btn.prop('disabled', true).html('<i class="fas fa-spinner fa-spin"></i>' + (label ? ' ' + escapeHtml(label) : ''));
        } else {
            $btn.prop('disabled', false);
            if ($btn.data('idle-html')) $btn.html($btn.data('idle-html'));
        }
    };

    // Mobile navigation drawer.
    window.toggleSidebar = function (open) {
        var body = document.body;
        if (typeof open !== 'boolean') open = !body.classList.contains('sidebar-open');
        body.classList.toggle('sidebar-open', open);
    };

    window.formatBytes = function (n) {
        n = Number(n) || 0;
        var units = ['B', 'KB', 'MB', 'GB', 'TB'];
        var i = 0;
        while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
        return (i === 0 ? n : n.toFixed(n >= 100 ? 0 : 1)) + ' ' + units[i];
    };

    window.formatNumber = function (n) {
        return (Number(n) || 0).toLocaleString();
    };

    window.timeAgo = function (iso) {
        if (!iso) return '';
        var s = Math.max(0, Math.round((Date.now() - new Date(iso).getTime()) / 1000));
        if (s < 60) return s + 's ago';
        if (s < 3600) return Math.round(s / 60) + ' min ago';
        if (s < 86400) return Math.round(s / 3600) + ' h ago';
        return new Date(iso).toLocaleString();
    };

    // poll(url, onData, intervalMs, keepGoing): GET url now and again
    // while keepGoing(data) returns true.
    window.poll = function (url, onData, intervalMs, keepGoing) {
        var timer = null;
        function tick() {
            $.getJSON(url).done(function (data) {
                onData(data);
                if (keepGoing(data)) timer = setTimeout(tick, intervalMs);
            }).fail(function () { timer = setTimeout(tick, intervalMs * 3); });
        }
        tick();
        return { stop: function () { clearTimeout(timer); } };
    };

    document.addEventListener('DOMContentLoaded', syncThemeIcon);
})();
