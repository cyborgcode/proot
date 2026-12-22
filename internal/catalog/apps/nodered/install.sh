need_node 23
npm_app node-red@5.0.12
cat >settings.js <<'JS'
// Written by phoned's store; reinstalling replaces it.
module.exports = {
    uiPort: process.env.APP_SOCK, // a private socket, so only phoned can connect
    flowFile: "flows.json",
    flowFilePretty: true,
    diagnostics: { enabled: true, ui: true },
    editorTheme: { tours: false },
    telemetry: { enabled: false, updateNotification: false },
};
JS
mkdir -p "$HOME/Node-RED"
