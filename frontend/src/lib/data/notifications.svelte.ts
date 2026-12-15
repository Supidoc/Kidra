import { notify } from '#lib/notify.ts';
import { auth } from './auth.svelte.ts';
import { apiUrl, pb } from './client.ts';
import { errorMessage } from './errors.ts';
import { applyNoticeEvent, unreadCount, type Notice } from './notifications.ts';

/**
 * The message center's shared state: the notices the user may see, kept current by a
 * realtime subscription. `start()` is idempotent (the sidebar and the page both call it);
 * `stop()` unsubscribes, e.g. when the sidebar goes away on logout.
 */
function createNotifications() {
	let notices = $state<Notice[]>([]);
	let loaded = $state(false);
	let started = false;
	let unsubscribe: (() => Promise<void>) | null = null;

	const unread = $derived(auth.record ? unreadCount(notices, auth.record.id) : 0);

	async function post(path: string) {
		const response = await fetch(apiUrl(path), {
			method: 'POST',
			headers: { Authorization: pb.authStore.token }
		});
		if (!response.ok) throw new Error(`${response.status} ${response.statusText}`);
	}

	return {
		get notices() {
			return notices;
		},
		get loaded() {
			return loaded;
		},
		/** Active notices the current user has not read. */
		get unread() {
			return unread;
		},
		async start() {
			if (started) return;
			started = true;
			try {
				notices = await pb.collection('notifications').getFullList<Notice>({ sort: '-lastSeen' });
				loaded = true;
				unsubscribe = await pb.collection('notifications').subscribe<Notice>('*', (event) => {
					notices = applyNoticeEvent(notices, event.action, event.record);
				});
			} catch (error) {
				started = false;
				notify.error(`Failed to load notifications: ${errorMessage(error)}`);
			}
		},
		async stop() {
			started = false;
			loaded = false;
			notices = [];
			await unsubscribe?.();
			unsubscribe = null;
		},
		async markRead(id: string) {
			try {
				await post(`/api/kidra/notifications/${encodeURIComponent(id)}/read`);
			} catch (error) {
				notify.error(`Failed to mark the notification read: ${errorMessage(error)}`);
			}
		},
		async markAllRead() {
			try {
				await post('/api/kidra/notifications/read-all');
			} catch (error) {
				notify.error(`Failed to mark the notifications read: ${errorMessage(error)}`);
			}
		}
	};
}

export const notifications = createNotifications();
