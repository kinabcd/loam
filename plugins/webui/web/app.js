// Wires the page together: shared stores, one Alpine component per region,
// and the SSE connection they all listen on.
import Alpine from './alpine.esm.js';
import { stream } from './stream.js';
import { registerStores } from './stores.js';
import { registerPanel } from './panel.js';
import { registerTools } from './tools.js';
import { sidebar } from './sidebar.js';
import { fileBrowser } from './filebrowser.js';
import { chat } from './chat.js';
import { editor } from './editor.js';

registerStores();
registerPanel();
registerTools();
Alpine.data('sidebar', sidebar);
Alpine.data('fileBrowser', fileBrowser);
Alpine.data('chat', chat);
Alpine.data('editor', editor);

stream.onLive = (live) => { Alpine.store('conn').live = live; };

// the components register their listeners while starting, so the connection
// opens after that
Alpine.start();
stream.connect();
