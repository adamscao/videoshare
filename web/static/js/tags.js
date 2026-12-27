// Tag editor used by the upload page and the admin dashboard.
// Usage: const editor = createTagInput(element, ['known tag', ...]); editor.get(); editor.set([...]);
function createTagInput(root, known = []) {
    const MAX_TAGS = 5;
    const MAX_LENGTH = 20;
    let tags = [];

    root.classList.add('tag-editor');
    const box = document.createElement('div');
    box.className = 'tag-box';
    const input = document.createElement('input');
    input.autocomplete = 'off';
    input.setAttribute('aria-label', '标签');
    input.enterKeyHint = 'done';
    const suggestions = document.createElement('div');
    suggestions.className = 'tag-suggestions';
    box.append(input);
    root.append(box, suggestions);

    const same = (a, b) => a.toLowerCase() === b.toLowerCase();

    function render() {
        box.querySelectorAll('.tag').forEach(el => el.remove());
        tags.forEach(tag => {
            const chip = document.createElement('span');
            chip.className = 'tag';
            chip.textContent = tag;
            const remove = document.createElement('button');
            remove.type = 'button';
            remove.textContent = '×';
            remove.setAttribute('aria-label', `× ${tag}`);
            remove.onclick = () => { tags = tags.filter(t => t !== tag); render(); };
            chip.append(remove);
            box.insertBefore(chip, input);
        });
        input.hidden = tags.length >= MAX_TAGS;
        renderSuggestions();
    }

    function renderSuggestions() {
        const typed = input.value.trim().toLowerCase();
        const matches = tags.length >= MAX_TAGS ? [] : known
            .filter(k => !tags.some(t => same(t, k)) && k.toLowerCase().includes(typed))
            .slice(0, 12);
        suggestions.replaceChildren(...matches.map(name => {
            const button = document.createElement('button');
            button.type = 'button';
            button.className = 'tag';
            button.textContent = name;
            // keep focus in the input, so the next tag can be typed right away
            button.onmousedown = e => e.preventDefault();
            button.onclick = () => { input.value = ''; add(name); };
            return button;
        }));
    }

    function add(text) {
        text.split(/[,，、;；\r\n]/).forEach(part => {
            const typed = part.trim().replace(/^[#＃]+/, '').trim().replace(/\s+/g, ' ');
            const tag = known.find(k => same(k, typed)) || [...typed].slice(0, MAX_LENGTH).join('').trim();
            if (tag && tags.length < MAX_TAGS && !tags.some(t => same(t, tag))) tags.push(tag);
        });
        render();
    }

    function commit() {
        const text = input.value;
        input.value = '';
        if (text.trim()) add(text); else renderSuggestions();
    }

    input.addEventListener('keydown', e => {
        if (e.isComposing || e.keyCode === 229) return; // Enter confirms a pinyin candidate
        if (e.key === 'Enter') {
            e.preventDefault();
            commit();
        } else if (e.key === 'Backspace' && !input.value && tags.length) {
            tags.pop();
            render();
        }
    });
    const onText = e => {
        if (!e.isComposing && /[,，、;；]/.test(input.value)) commit(); else renderSuggestions();
    };
    input.addEventListener('input', onText);
    input.addEventListener('compositionend', () => onText({ isComposing: false }));
    // No commit on blur: the layout would shift under the button being clicked.
    // get() picks up text that was typed but not confirmed.
    box.addEventListener('click', e => { if (e.target === box) input.focus(); });

    render();
    return {
        get() { commit(); return [...tags]; },
        set(list) { tags = []; input.value = ''; add((list || []).join(',')); },
        setPlaceholder(text) { input.placeholder = text; },
    };
}
