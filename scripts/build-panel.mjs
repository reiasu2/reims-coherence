import { copyFileSync, mkdirSync } from 'node:fs';

// Reims-Go v0.3.0 checks the view under panelDir but serves it from the plugin root.
mkdirSync('panel/panel', { recursive: true });
copyFileSync('panel/index.html', 'panel/panel/index.html');
