# Mission Control

Choose **Work → Mission Control** during project setup. Preview lists the proposed roles, app dependencies and layout. Applying uses the regular project setup API. An administrator can install missing apps through the registry. Check setup warnings for missing grants, existing agents that need attachments, and providers that need configuring.

## Launch a team

1. In Conversations, ask Helper to draft a mission. You can start with an empty project that has Missions installed. The Mission Control preset also offers a preconfigured lead and independent reviewer.
2. Agree on the outcome, checks, deadline, approvals and number of new specialists. Set a token or spending limit only if needed. For a Manager and a File Manager, the specialist limit is one. The lead can verify the work. For independent review, select a separate running reviewer.
3. Review the saved draft in **Missions** or **Mission progress**. Ask Helper to revise the same draft if anything needs to change. The draft stays in Missions until you act on it.
4. Ask Helper to launch the reviewed mission in chat or launch it in Missions. Helper must use the exact mission ID and reviewed revision. If the draft has changed, review it again before launching.
5. For a new team, Manager receives Missions, A2A when available and scoped project management tools. If provisioning succeeds but launch fails, check Agents and Missions before retrying. Ask Helper to adjust limits or resume from chat. Agents use their connected communication apps for clarification.

A budget target is advisory unless a hard stop is selected. Hard stops depend on measured usage and the watch interval. Approval instructions guide the team. Platform grants remain the access boundary. Direct automation can still use the existing mission start tool.

## Read the map

Team is the default. By app groups agents by their recent activity or attached apps. Dragging a card changes its visual location only. The project-only setting includes project installs and connected shared tools. In All projects, select a project card to focus its team and shared app summaries. Search matches agents, status and apps. Compact mode and paging limit the number of cards on screen. Active participants can appear alongside the current page.

History queries retained project activity. Filter by time, agent or app, contract, project or trace. Select an entry to follow related calls and records within the loaded history. Load older pages to extend the chain. Replay shows the ordered actions on the current inventory, with playback speed and seeking. It never calls tools. A missing historical resource can still appear in the timeline without a card. Live activity continues while viewing a replay.

## App contract and rollout

Use app-sdk v0.131.0. Map existing AppBus topics through the manifest's activity declarations, use stable public record identifiers, and propagate the SDK activity trace on request-scoped events. Use the existing summary export for initial state and its change topics for refresh. Omit prompts, private messages, URLs, credentials and file contents. Apps without declarations still appear through inventory and native Server receipts.

Use Missions 0.11.0, A2A 0.8.0, Conversations 0.50.0, Processes 0.35.0, Tasks 3.8.0 and Storage 0.17.0 as the integration baseline. Check the apps’ minimum platform versions before installing them. Chat launch requires Missions to expose `mission_preview` and `mission_launch`.
