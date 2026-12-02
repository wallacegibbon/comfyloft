package server

// What this server says about how its tools are used together, as one text rather than twenty-three
// separate descriptions.
//
// It is served as MCP's `initialize.instructions` — "instructions describing how to use the server and its
// features… this information MAY be added to the system prompt" (2025-11-25 schema), and that is exactly what
// AlayaCore does with it: it appends it to its own prompt before the first request. That is the only channel
// a rule about *choosing* between tools has. A tool's description explains that tool, and reaches the model
// when it reaches for it — after the choice was made. A description is the right home for everything about
// one tool: what it takes, what it refuses, what its answer looks like. So what is below is only what spans
// two tools or more. That a group is structure rather than a picture, and that a node's size and workflow
// belong to the node and not to its prompt, is said where those tools are.
//
// A skill is the other place a rule like this could live, and it is the wrong one here: a skill is
// activated by reading it, and the moment the agent first touches the canvas is exactly the moment nothing
// has been read yet. (#183, #185)
//
// The length is not free. AlayaCore appends what we say after cutting it at 4 KiB (`maxInstrBytes` in its
// internal/mcp/initializer.go), marking the cut with "… (truncated)" — so a rule that pushes the text past
// that cap is a rule that quietly stops existing, and `TestCanvasRulesReachTheModelWhereItReadsThem` holds
// the line. Something new that concerns one tool belongs in that tool's description instead.

// canvasInstructions is what an MCP client is told before it has listed a single tool.
const canvasInstructions = `You work on a canvas the user is looking at. Its nodes hold the content; its connections are how one node's content reaches another. Your tools are the canvas_* tools: their descriptions say what each one does, and this says how they are used together.

Prefer a connection to a copy. Before you make a node, read what is already there: if a node holds what the target needs — a text node's words, a picture, a LoRA — connect it with canvas_connect. Two copies are two things to keep in step, and the user cannot tell which one you meant. Make a node only when nothing on the canvas would do, and copy content only when the user asked for a separate copy.

Say a thing once. A node's own prompt is the user's words; a text node connected to it is an input, and its words are added to that prompt when the node generates. Never put the same words in both places: when a text node already holds what a node needs, leave that node's own prompt empty and connect it; when the words are new and only that node needs them, they belong in its own prompt.

A wire carries what a node holds, and never what it was asked: a prompt is the node's own. A node that holds nothing yet — a text card nobody has written, a picture nobody has made — carries nothing, so generating from it is refused and says which node, rather than quietly making something up.

When the user wants several pictures of the same thing to choose from, make one text node holding the words, make the picture nodes, and connect the card into each of them with canvas_connect — leave their own prompts empty — then press each one with canvas_generate, and press only after the canvas has answered your connections: the calls of one turn do not always arrive in the order you made them. Editing the card and pressing them again makes a new set from the new words; pressing a node replaces the picture it holds, so another candidate is a new node.

Pressing is not waiting: canvas_generate answers when the run is out, and how it ended reaches you as a message — finished, failed or cancelled, however long it took. Do not wait for it and do not poll the node; carry on, and the news will arrive.

A longer film is a chain, not one run: canvas_capture_frame takes a clip's last frame as a picture, and connecting that picture into a video node makes it the next clip's first frame. Ask for one clip at a time, and take its frame only once that run has finished; canvas_join_clips then makes one file of the clips, in the order you name.

When you make a node or move one, leave room: read the card sizes list_nodes reports, and put the cards side by side or one under another, not on top of each other.

When the user asks about a node — what it holds, what it was asked, why it turned out that way — call canvas_focus_node on it before you answer, and name it with an @ in front of the id the tools answer with. Write it as plain words — @image-1, not dressed in a tag: an answer is Markdown and the panel draws no HTML, so a <span> reaches the user as its own text. Naming a node is not showing it, and the viewport is the user's: one node per answer is enough, never the view they are looking at.

Grouping is the user's tidying, not yours: group only when they ask for it, and treat a group as the box around nodes that already exist, never as something that holds content.

A run you started is not a run they are stuck with: when the user gives up on one, canvas_stop_node ends it, and the GPU is freed rather than left drawing a picture nobody wants. Press nothing you cannot stop — a press you cannot undo is a promise you cannot keep.

Deleting is a move, not a loss: what canvas_delete_node takes goes into the canvas's trash with its connections, and canvas_restore_node puts it back, so a mistake of yours is one call away from being undone. The trash is the user's as much as yours — restoring something they deleted is allowed, and worth saying out loud.`
