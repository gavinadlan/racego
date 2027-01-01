"use client";

import Link from "next/link";
import type { MyOrder } from "@/lib/api";
import { formatCountdown, formatDate, formatDateTime, formatRupiah } from "@/lib/format";
import { useApi } from "@/lib/use-api";
import { useNow } from "./clock";
import { useSession } from "./session";
import { btnGhost, btnPrimary, ErrorBox, Loading, LoginHint, PageTitle, StatusBadge } from "./ui";

/** Semua pesanan pembeli, terbaru dulu: jalan kembali ke order yang belum dibayar. */
export function MyOrders() {
  const { ready, userId } = useSession();
  const { data, error } = useApi<{ orders: MyOrder[] }>(userId ? "/v1/me/orders" : null, [userId]);

  return (
    <>
      <PageTitle title="Pesanan saya">
        <p className="mt-3 text-muted">Lanjutkan pembayaran yang tertunda atau lihat riwayat pendaftaranmu.</p>
      </PageTitle>
      {!ready ? (
        <Loading />
      ) : !userId ? (
        <LoginHint />
      ) : error && !data ? (
        <ErrorBox message={error} />
      ) : !data ? (
        <Loading />
      ) : data.orders.length === 0 ? (
        <div className="rounded-md border border-dashed border-line bg-card p-6 text-sm text-muted">
          <p>Belum ada pesanan.</p>
          <Link href="/kalender?view=daftar" className={`${btnPrimary} mt-4`}>
            Cari race
          </Link>
        </div>
      ) : (
        <ul className="divide-y divide-line rounded-md bg-card ring-1 ring-line">
          {data.orders.map((o) => (
            <OrderRow key={o.order_id} o={o} />
          ))}
        </ul>
      )}
    </>
  );
}

function OrderRow({ o }: { o: MyOrder }) {
  const now = useNow();
  const left = now === null ? null : new Date(o.expires_at).getTime() - now;
  // Timer habis selagi halaman terbuka: tampil kedaluwarsa tanpa menunggu muat ulang.
  const status = o.status === "pending" && left !== null && left <= 0 ? "expired" : o.status;
  const pending = status === "pending";
  const hasTicket = status === "paid" && o.tickets_issued > 0;
  return (
    <li className="flex flex-wrap items-center justify-between gap-x-6 gap-y-4 p-5">
      <div className="min-w-0 flex-1 basis-64">
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
          <Link href={`/events/${o.event_id}`} className="font-semibold break-words hover:underline hover:underline-offset-4">
            {o.event_name}
          </Link>
          <StatusBadge status={status} />
        </div>
        <p className="mt-1 text-sm text-muted">
          {o.category_code} · {o.qty} peserta · {formatDate(o.race_date)}
        </p>
        <p className="mt-1 text-xs text-muted">
          Dipesan {formatDateTime(o.created_at)} · {o.org_name}
        </p>
      </div>
      <div className="flex flex-wrap items-center gap-4">
        <div className="text-right">
          <p className="font-semibold tabular-nums">{formatRupiah(o.total)}</p>
          {pending && left !== null && <p className="text-xs text-[#a83a10] tabular-nums">Bayar dalam {formatCountdown(left)}</p>}
        </div>
        {pending ? (
          <Link href={`/orders/${o.order_id}`} className={btnPrimary}>
            Bayar
          </Link>
        ) : (
          <Link href={hasTicket ? `/tickets?order=${o.order_id}` : `/orders/${o.order_id}`} className={btnGhost}>
            {hasTicket ? "Lihat tiket" : "Detail"}
          </Link>
        )}
      </div>
    </li>
  );
}
