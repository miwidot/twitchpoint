import streamDeck, {
	action,
	SingletonAction,
	type DidReceiveSettingsEvent,
	type KeyDownEvent,
	type WillAppearEvent,
	type WillDisappearEvent,
} from "@elgato/streamdeck";

import { errorFace, faceFor, loadingFace, primeReady, type Field } from "./faces.js";
import type { Poller, PollState } from "./poller.js";
import { renderKey, toDataUrl } from "./render.js";

/** Per-key settings (the rest of the settings are global, see plugin.ts). */
type Settings = {
	/** Off by default: draw a Prime-blue band on top while the free Prime sub is ready. */
	primeHighlight?: boolean;
};

let poller: Poller | undefined;
const registered: TwitchpointAction[] = [];

export function attachPoller(p: Poller): void {
	poller = p;
}

/** Re-renders every visible key from the given state. */
export function renderAll(state: PollState): void {
	for (const a of registered) a.renderVisible(state);
}

function visibleCount(): number {
	return registered.reduce((n, a) => n + [...a.actions].length, 0);
}

abstract class TwitchpointAction extends SingletonAction<Settings> {
	abstract readonly field: Field;

	constructor() {
		super();
		registered.push(this);
	}

	/** Which visible keys of this action have the Prime highlight on, by action id. */
	private readonly primeOn = new Map<string, boolean>();

	private image(state: PollState, primeHighlight: boolean): string {
		const face =
			state.kind === "ok"
				? faceFor(this.field, state.summary)
				: state.kind === "error"
					? errorFace(this.field, state.message)
					: loadingFace(this.field);
		if (primeHighlight && state.kind === "ok" && primeReady(state.summary)) face.primeReady = true;
		return toDataUrl(renderKey(face));
	}

	renderVisible(state: PollState): void {
		const plain = this.image(state, false);
		const lit = this.image(state, true);
		for (const a of this.actions) {
			if (a.isKey()) void a.setImage(this.primeOn.get(a.id) ? lit : plain);
		}
	}

	override async onWillAppear(ev: WillAppearEvent<Settings>): Promise<void> {
		this.primeOn.set(ev.action.id, ev.payload.settings.primeHighlight === true);
		if (!poller) return;
		if (ev.action.isKey()) {
			await ev.action.setTitle("");
			await ev.action.setImage(this.image(poller.state, this.primeOn.get(ev.action.id) === true));
		}
		poller.start();
	}

	override async onDidReceiveSettings(ev: DidReceiveSettingsEvent<Settings>): Promise<void> {
		this.primeOn.set(ev.action.id, ev.payload.settings.primeHighlight === true);
		if (poller && ev.action.isKey()) await ev.action.setImage(this.image(poller.state, this.primeOn.get(ev.action.id) === true));
	}

	override onWillDisappear(ev: WillDisappearEvent<Settings>): void {
		this.primeOn.delete(ev.action.id);
		// Stop polling when no Twitchpoint key is on screen (other page/profile).
		// The SDK removes the disappearing action after this handler runs.
		setTimeout(() => {
			if (visibleCount() === 0) poller?.stop();
		}, 0);
	}

	override async onKeyDown(ev: KeyDownEvent<Settings>): Promise<void> {
		if (!poller) return;
		await poller.refreshNow();
		if (poller.state.kind === "error") {
			await ev.action.showAlert();
			streamDeck.logger.warn(`refresh failed: ${poller.state.message} (${poller.baseUrl})`);
		}
	}
}

@action({ UUID: "com.twitchpoint.streamdeck.watching" })
export class WatchingAction extends TwitchpointAction {
	readonly field = "watching" as const;
}

@action({ UUID: "com.twitchpoint.streamdeck.drop-progress" })
export class DropProgressAction extends TwitchpointAction {
	readonly field = "drop-progress" as const;
}

@action({ UUID: "com.twitchpoint.streamdeck.drop-position" })
export class DropPositionAction extends TwitchpointAction {
	readonly field = "drop-position" as const;
}

@action({ UUID: "com.twitchpoint.streamdeck.next-drop" })
export class NextDropAction extends TwitchpointAction {
	readonly field = "next-drop" as const;
}

@action({ UUID: "com.twitchpoint.streamdeck.campaign-eta" })
export class CampaignEtaAction extends TwitchpointAction {
	readonly field = "campaign-eta" as const;
}

@action({ UUID: "com.twitchpoint.streamdeck.next-game" })
export class NextGameAction extends TwitchpointAction {
	readonly field = "next-game" as const;
}
