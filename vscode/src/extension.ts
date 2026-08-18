import * as vscode from 'vscode';

// The extension is deliberately thin. All the work happens in the ai engine,
// which the CLI and the desktop window also use. One brain, three faces.

function engineUrl(): string {
  return vscode.workspace.getConfiguration('superman').get('engineUrl', 'http://localhost:7717');
}

async function engineUp(): Promise<boolean> {
  try {
    const c = new AbortController();
    const timer = setTimeout(() => c.abort(), 1500);
    const r = await fetch(engineUrl() + '/api/providers', { signal: c.signal });
    clearTimeout(timer);
    return r.ok;
  } catch { return false; }
}

export function activate(context: vscode.ExtensionContext) {
  const out = vscode.window.createOutputChannel('superman');

  context.subscriptions.push(
    vscode.commands.registerCommand('superman.open', async () => {
      vscode.env.openExternal(vscode.Uri.parse(engineUrl()));
    })
  );

  context.subscriptions.push(
    vscode.commands.registerCommand('superman.do', async () => {
      const folder = vscode.workspace.workspaceFolders?.[0];
      if (!folder) {
        vscode.window.showErrorMessage('Open a project folder first.');
        return;
      }

      if (!(await engineUp())) {
        const pick = await vscode.window.showErrorMessage(
          'The ai engine is not running. Start it with:  superman app', 'Copy command');
        if (pick) { vscode.env.clipboard.writeText('superman app'); }
        return;
      }

      const request = await vscode.window.showInputBox({
        prompt: 'What should it do?',
        placeHolder: 'add retry with backoff to the webhook handler'
      });
      if (!request) { return; }

      const providers = await (await fetch(engineUrl() + '/api/providers')).json() as any[];
      const ready = providers.filter(p => p.ready);
      if (!ready.length) {
        vscode.window.showErrorMessage('No main AI configured. Run:  superman providers');
        return;
      }
      const chosen = ready.length === 1 ? ready[0].name : await vscode.window.showQuickPick(
        ready.map(p => ({ label: p.name, description: p.model })),
        { placeHolder: 'Which main AI should guide?' }
      ).then(x => x?.label);
      if (!chosen) { return; }

      out.show(true);
      out.appendLine(`> ${request}`);

      const start = await fetch(engineUrl() + '/api/start', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ project: folder.uri.fsPath, request, provider: chosen })
      });
      if (!start.ok) {
        vscode.window.showErrorMessage(await start.text());
        return;
      }
      const { id } = await start.json() as { id: string };

      await vscode.window.withProgress(
        { location: vscode.ProgressLocation.Notification, title: 'superman', cancellable: false },
        async (progress) => {
          let shown = 0;
          for (;;) {
            await new Promise(r => setTimeout(r, 1000));
            const t = await (await fetch(`${engineUrl()}/api/task?id=${id}`)).json() as any;

            for (; shown < t.log.length; shown++) { out.appendLine(t.log[shown]); }
            progress.report({ message: t.state.replace(/_/g, ' ') });

            if (t.state === 'needs_answer') {
              vscode.window.showWarningMessage('Guide needs detail: ' + t.question);
              return;
            }
            if (t.state === 'awaiting_approval') {
              // Review happens in the app window, where the diff is readable.
              const pick = await vscode.window.showInformationMessage(
                `${t.changes.length} file(s) ready to review`, 'Review changes');
              if (pick) { vscode.env.openExternal(vscode.Uri.parse(engineUrl())); }
              return;
            }
            if (t.state === 'done') {
              vscode.window.showInformationMessage(
                `superman: done — $${t.cost_usd.toFixed(4)}`);
              return;
            }
            if (t.state === 'failed') {
              vscode.window.showErrorMessage('superman failed: ' + t.error);
              return;
            }
          }
        }
      );
    })
  );
}

export function deactivate() {}
