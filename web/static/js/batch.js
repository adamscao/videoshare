// Admin dashboard: row selection, batch actions and live subtitle status.
// Uses createTagInput (tags.js) and showNotification (dashboard.html).
(() => {
    const $ = id => document.getElementById(id);
    const rows = () => [...document.querySelectorAll('#videosTable tr')];
    const box = row => row.querySelector('.row-select');
    const visible = row => row.style.display !== 'none';
    const selected = () => rows().filter(row => box(row).checked);
    const selectAll = $('selectAll');
    if (!selectAll) return; // no videos

    /* Selection. Rows hidden by the filter are never selected, so an action
       cannot hit a video that is not on screen. */
    let lastClicked = null;

    function refresh() {
        const all = rows().filter(visible);
        const count = selected().length;
        rows().forEach(row => row.classList.toggle('selected', box(row).checked));
        selectAll.checked = count > 0 && count === all.length;
        selectAll.indeterminate = count > 0 && count < all.length;
        $('batchCount').textContent = count;
        $('batchBar').hidden = count === 0;
        document.body.classList.toggle('has-selection', count > 0);
    }

    function dropHidden() {
        rows().forEach(row => { if (!visible(row)) box(row).checked = false; });
        lastClicked = null;
        refresh();
    }

    function clearSelection() {
        rows().forEach(row => { box(row).checked = false; });
        refresh();
    }

    $('videosTable').addEventListener('click', e => {
        if (!e.target.matches('.row-select')) return;
        const row = e.target.closest('tr');
        if (e.shiftKey && lastClicked) {
            const list = rows().filter(visible);
            const [from, to] = [list.indexOf(lastClicked), list.indexOf(row)].sort((a, b) => a - b);
            list.slice(from, to + 1).forEach(r => { box(r).checked = e.target.checked; });
        }
        lastClicked = row;
        refresh();
    });
    selectAll.addEventListener('change', () => {
        rows().filter(visible).forEach(row => { box(row).checked = selectAll.checked; });
        refresh();
    });
    $('batchClear').addEventListener('click', clearSelection);
    document.addEventListener('rowsfiltered', dropHidden);

    /* Dialog */
    const dialog = $('batchDialog');
    const submit = $('batchSubmit');
    const known = [...document.querySelectorAll('#tagFilter [data-tag]')].map(el => el.dataset.tag);
    const addInput = createTagInput($('batchTags'), known);
    addInput.setPlaceholder('输入后按回车或逗号');
    let action = '';
    let targets = [];
    let busy = false;

    function show(kind, title, text, button) {
        action = kind;
        dialog.querySelectorAll('[data-for]').forEach(el => { el.hidden = !el.dataset.for.split(' ').includes(kind); });
        $('batchTitle').textContent = title;
        $('batchText').textContent = text;
        $('batchCancel').hidden = kind === 'result';
        submit.textContent = button;
        submit.className = 'btn ' + (kind === 'delete' ? 'btn-danger' : 'btn-primary');
        submit.disabled = false;
        if (!dialog.open) dialog.showModal();
    }

    function fillList(lines) {
        $('batchList').replaceChildren(...lines.map(line => {
            const li = document.createElement('li');
            li.textContent = line;
            return li;
        }));
    }

    function subtitleText() {
        const list = targets.filter(row => $('batchOverwrite').checked || !('hasSubtitle' in row.dataset));
        const minutes = Math.round(list.reduce((sum, row) => sum + Number(row.dataset.duration), 0) / 60);
        const length = minutes >= 60 ? `${Math.floor(minutes / 60)} 小时 ${minutes % 60} 分钟` : `${minutes} 分钟`;
        $('batchText').textContent = list.length
            ? `将为 ${list.length} 个视频生成字幕，总时长约 ${length}。按时长收取 API 费用，逐个排队处理，可以关闭页面。`
            : '所选视频都已有字幕。';
        submit.disabled = list.length === 0;
    }

    const open = {
        'add-tags'() {
            addInput.set([]);
            show('add-tags', `给 ${targets.length} 个视频添加标签`, '原有标签会保留。超过 5 个的视频不会改动，并会列出来。', '添加');
            $('batchTags').querySelector('input').focus();
        },
        'remove-tags'() {
            const counts = new Map();
            targets.forEach(row => row.querySelectorAll('[data-tag]').forEach(el =>
                counts.set(el.dataset.tag, (counts.get(el.dataset.tag) || 0) + 1)));
            if (!counts.size) return showNotification('所选视频没有标签', 'error');
            $('batchRemoveTags').replaceChildren(...[...counts].map(([tag, count]) => {
                const button = document.createElement('button');
                button.type = 'button';
                button.className = 'tag';
                button.textContent = `${tag} (${count})`;
                button.dataset.remove = tag;
                button.onclick = () => {
                    button.classList.toggle('active');
                    submit.disabled = !$('batchRemoveTags').querySelector('.active');
                };
                return button;
            }));
            show('remove-tags', `从 ${targets.length} 个视频移除标签`, '点选要移除的标签：', '移除');
            submit.disabled = true;
        },
        'generate-subtitles'() {
            const existing = targets.filter(row => 'hasSubtitle' in row.dataset).length;
            $('batchOverwrite').checked = false;
            show('generate-subtitles', '生成字幕', '', '开始');
            $('overwriteRow').hidden = existing === 0;
            $('overwriteText').textContent = `其中 ${existing} 个已有字幕，也重新生成（会覆盖，包括自己上传的）`;
            subtitleText();
        },
        'delete'() {
            fillList(targets.map(row => row.dataset.title));
            $('deleteCount').textContent = targets.length;
            $('batchConfirm').value = '';
            show('delete', `删除 ${targets.length} 个视频`, '', '删除');
            submit.disabled = true;
            $('batchConfirm').focus();
        },
    };

    $('batchBar').addEventListener('click', e => {
        const button = e.target.closest('[data-batch]');
        if (!button) return;
        targets = selected();
        open[button.dataset.batch]();
    });
    $('batchOverwrite').addEventListener('change', subtitleText);
    $('batchConfirm').addEventListener('input', () => {
        submit.disabled = $('batchConfirm').value.trim() !== String(targets.length);
    });
    $('batchCancel').addEventListener('click', () => dialog.close());
    dialog.addEventListener('cancel', e => { if (busy) e.preventDefault(); });
    dialog.addEventListener('close', () => { if (action === 'result') location.reload(); });

    $('batchForm').addEventListener('submit', async e => {
        e.preventDefault();
        if (busy) return;
        if (action === 'result') return dialog.close();

        const body = { action };
        if (action === 'add-tags') {
            body.tags = addInput.get();
            if (!body.tags.length) return;
        }
        if (action === 'remove-tags') {
            body.tags = [...$('batchRemoveTags').querySelectorAll('.active')].map(el => el.dataset.remove);
        }
        if (action === 'generate-subtitles') body.overwrite = $('batchOverwrite').checked;

        busy = true;
        submit.disabled = $('batchCancel').disabled = true;
        const total = { done: 0, skipped: 0, errors: [] };
        const ids = targets.map(row => Number(row.dataset.id));
        let stopped = '';
        // Small groups, so deleting many videos does not run into the proxy timeout
        for (let i = 0; i < ids.length && !stopped; i += 10) {
            submit.textContent = `${i}/${ids.length}`;
            try {
                const response = await fetch('/api/admin/videos/batch', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ ...body, ids: ids.slice(i, i + 10) }),
                });
                const result = await response.json();
                if (!response.ok) throw new Error(result.error || response.status);
                total.done += result.done;
                total.skipped += result.skipped;
                total.errors.push(...result.errors);
            } catch (error) {
                stopped = `处理到第 ${i + 1} 个时中断：${error.message}`;
            }
        }
        busy = false;
        $('batchCancel').disabled = false;

        const summary = [`完成 ${total.done} 个`];
        if (total.skipped) summary.push(`无需处理 ${total.skipped} 个`);
        if (total.errors.length) summary.push(`失败 ${total.errors.length} 个`);
        fillList([...(stopped ? [stopped] : []), ...total.errors.map(x => `${x.title || x.id}：${x.error}`)]);
        show('result', '处理结果', summary.join('，'), '知道了');
        $('batchList').hidden = !stopped && !total.errors.length;
    });

    /* Subtitle status: re-read the page and swap only the subtitle cells, so
       the selection and open dialogs stay as they are. */
    let timer = null;

    function refreshQueue() {
        const count = state => document.querySelectorAll(`[data-subtitle-pending="${state}"]`).length;
        const queued = count('queued');
        const running = count('processing');
        $('subtitleQueue').hidden = queued + running === 0;
        $('cancelQueue').hidden = queued === 0;
        $('subtitleQueueText').textContent = `字幕：${running} 个生成中，${queued} 个排队`;
        clearTimeout(timer);
        if (queued + running) timer = setTimeout(poll, 5000);
    }

    async function poll() {
        try {
            const page = new DOMParser().parseFromString(await (await fetch('/admin/dashboard')).text(), 'text/html');
            page.querySelectorAll('[data-subtitle-cell]').forEach(fresh => {
                const cell = document.querySelector(`[data-subtitle-cell="${fresh.dataset.subtitleCell}"]`);
                if (!cell || cell.innerHTML === fresh.innerHTML) return;
                cell.innerHTML = fresh.innerHTML;
                cell.closest('tr').toggleAttribute('data-has-subtitle', fresh.closest('tr').hasAttribute('data-has-subtitle'));
            });
        } catch (error) { /* offline, try again */ }
        refreshQueue();
    }

    $('cancelQueue').addEventListener('click', async () => {
        try {
            const response = await fetch('/api/admin/subtitles/cancel', { method: 'POST' });
            const result = await response.json();
            if (!response.ok) throw new Error();
            showNotification(`已取消 ${result.cancelled} 个，正在生成的会做完`, 'success');
        } catch (error) {
            showNotification('取消失败', 'error');
        }
        poll();
    });

    // The browser may put the old search text back after a reload
    window.addEventListener('pageshow', applyFilter);
    dropHidden();
    refreshQueue();
})();
