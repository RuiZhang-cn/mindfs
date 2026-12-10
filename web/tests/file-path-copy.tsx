import React from "react";
import { createRoot } from "react-dom/client";
import { DefaultListView } from "../src/components/DefaultListView";
import { FileTree } from "../src/components/FileTree";
import { FileViewer } from "../src/components/FileViewer";
import { I18nProvider } from "../src/i18n";
import { bootstrapService } from "../src/services/bootstrap";
import type { FileEntry } from "../src/services/directorySort";
import { e2eeService } from "../src/services/e2ee";
import type { FilePayload } from "../src/services/file";
import { FileEditStore } from "../src/services/fileEditing";
import "../src/index.css";

bootstrapService.canUseProtectedAPI = () => true;
e2eeService.protectedFetch = (input, init) => fetch(input, init);
e2eeService.parseProtectedJSONResponse = (response) => response.json();

const ROOT_ID = "road-transport-boot";
const ROOT_PATH = "C:\\xiangmu\\road-transport-boot";
const DOC_REL_PATH = "docs/AI智运-TTS文本下发-前端开发文档.md";
const DOC_NAME = "AI智运-TTS文本下发-前端开发文档.md";

const treeEntries: FileEntry[] = [
  {
    name: ROOT_ID,
    path: ROOT_ID,
    is_dir: true,
    is_root: true,
    root_path: ROOT_PATH,
  },
];

const treeChildrenByPath: Record<string, FileEntry[]> = {
  [`${ROOT_ID}:.`]: [
    { name: "docs", path: "docs", is_dir: true },
  ],
  [`${ROOT_ID}:docs`]: [
    { name: DOC_NAME, path: DOC_REL_PATH, is_dir: false, size: 2048 },
  ],
};

const listEntries: FileEntry[] = [
  { name: DOC_NAME, path: DOC_REL_PATH, is_dir: false, size: 2048 },
];

const sampleFile: FilePayload = {
  root: ROOT_ID,
  name: DOC_NAME,
  path: DOC_REL_PATH,
  content: "# TTS\n",
  encoding: "utf-8",
  truncated: false,
  size: 6,
  ext: ".md",
};

function Fixture() {
  const [treeSelectCount, setTreeSelectCount] = React.useState(0);
  const [listClickCount, setListClickCount] = React.useState(0);
  const [listAtRoot, setListAtRoot] = React.useState(false);
  const [editStore] = React.useState(
    () =>
      new FileEditStore({
        load: async () => ({ ...sampleFile, revision: "rev-1" }),
        save: async (_rootId, _path, content) => ({ ...sampleFile, content, revision: "rev-2" }),
      }),
  );

  return (
    <I18nProvider>
      <div style={{ display: "grid", gridTemplateColumns: "260px 1fr 1fr", height: "100dvh", gap: "8px" }}>
        <aside data-testid="tree-panel" style={{ display: "flex", flexDirection: "column", minHeight: 0, borderRight: "1px solid var(--border-color)" }}>
          <FileTree
            entries={treeEntries}
            childrenByPath={treeChildrenByPath}
            expanded={[ROOT_ID, `${ROOT_ID}:docs`]}
            sortMode="name-asc"
            rootId={ROOT_ID}
            onSelectFile={() => setTreeSelectCount((value) => value + 1)}
          />
        </aside>
        <section data-testid="list-panel" style={{ display: "flex", flexDirection: "column", minHeight: 0, borderRight: "1px solid var(--border-color)" }}>
          <div style={{ padding: "4px 8px", borderBottom: "1px solid var(--border-color)" }}>
            <button type="button" data-testid="toggle-list-root" onClick={() => setListAtRoot((value) => !value)}>
              Toggle root
            </button>
          </div>
          <DefaultListView
            root={ROOT_ID}
            rootPath={ROOT_PATH}
            path={listAtRoot ? "" : "docs"}
            entries={listEntries}
            sortMode="name-asc"
            sortControlValue="inherit"
            currentViewMode="file-browser"
            onItemClick={() => setListClickCount((value) => value + 1)}
          />
        </section>
        <section data-testid="viewer-panel" style={{ display: "flex", flexDirection: "column", minHeight: 0 }}>
          <FileViewer
            rootPath={ROOT_PATH}
            editStore={editStore}
            file={sampleFile}
            onFileUpdated={() => {}}
            onFileSaved={() => {}}
          />
        </section>
      </div>
      <output data-testid="tree-select-count">{treeSelectCount}</output>
      <output data-testid="list-click-count">{listClickCount}</output>
    </I18nProvider>
  );
}

createRoot(document.getElementById("root")!).render(<Fixture />);
