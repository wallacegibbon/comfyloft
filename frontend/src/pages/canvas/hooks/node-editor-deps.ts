import type { Dispatch, SetStateAction } from "react";
import type { CanvasConnection, CanvasNodeData } from "@/types/canvas";

/**
 * The canvas owns the node graph; an editor only knows how to add to it.
 *
 * Every editor below spawns a child node beside its source, selects it, opens its composer and then
 * runs one generation request. None of them is handed the graph: they take the node they were handed
 * and append to it. When an editor needs to know what is already on the canvas — to place a child
 * clear of it (#370) — it reads it from the updater it is already inside, `setNodes((prev) => …)`,
 * which is the page's own list at the moment React commits it, not a second copy the page has to keep
 * in step. So the whole surface they need is a handful of setters plus the request registry. Passing
 * that in as one object keeps the editors a closed module that can be tested by handing it fakes,
 * instead of a closure over fifty pieces of component state.
 */
export type NodeEditorDeps = {
    setNodes: Dispatch<SetStateAction<CanvasNodeData[]>>;
    setConnections: Dispatch<SetStateAction<CanvasConnection[]>>;
    setSelectedNodeIds: Dispatch<SetStateAction<Set<string>>>;
    setSelectedConnectionId: Dispatch<SetStateAction<string | null>>;
    setDialogNodeId: Dispatch<SetStateAction<string | null>>;
    setRunningNodeId: Dispatch<SetStateAction<string | null>>;
    closeNodeTool: () => void;
    startGenerationRequest: (targetNodeId: string, originNodeId: string, runningId?: string, controller?: AbortController, expectedProgressCount?: number) => AbortController;
    finishGenerationRequest: (targetNodeId: string, controller: AbortController) => void;
};
