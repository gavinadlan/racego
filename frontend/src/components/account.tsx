"use client";

import Link from "next/link";
import { useRouter, useSearchParams } from "next/navigation";
import { useState } from "react";
import { ApiError, deleteRunnerProfile, JERSEY_SIZES, safeNext, saveRunnerProfile, updateMe, type Me, type RunnerProfile } from "@/lib/api";
import { useApi } from "@/lib/use-api";
import { useSession } from "./session";
import { btnGhost, btnPrimary, ErrorBox, Field, inputCls, inputErr, Loading, LoginHint, PageTitle } from "./ui";
import { ConfirmDialog } from "./ui-client";

const ROLE_LABEL: Record<string, string> = { owner: "Owner", admin: "Admin", finance: "Keuangan", rpc_staff: "Staf race pack" };

export function AccountView() {
  const params = useSearchParams();
  const isNew = params.get("baru") === "1";
  const next = safeNext(params.get("next"));
  const { ready, me } = useSession();

  if (!ready) return <Loading />;
  if (!me) return <LoginHint />;
  return (
    <div className="mx-auto max-w-xl">
      <PageTitle title={isNew ? "Lengkapi profil" : "Akun"}>
        {isNew && <p className="mt-3 text-muted">Akun kamu sudah dibuat. Isi nama sesuai KTP supaya data peserta terisi otomatis saat mendaftar race.</p>}
      </PageTitle>
      <ProfileForm key={me.id} me={me} isNew={isNew} next={next} />
      {!isNew && <RunnerSection key={`lari-${me.id}`} />}
      {!isNew && <AccountExtras me={me} />}
    </div>
  );
}

function ProfileForm({ me, isNew, next }: { me: Me; isNew: boolean; next: string }) {
  const router = useRouter();
  const { refresh } = useSession();
  const [name, setName] = useState(me.name);
  const [phone, setPhone] = useState(me.phone ?? "");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [saved, setSaved] = useState(false);

  async function submit(e: React.FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    setSaved(false);
    try {
      const updated = await updateMe({ name, phone });
      await refresh();
      if (isNew) {
        router.push(next);
        return;
      }
      setPhone(updated.phone ?? "");
      setSaved(true);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Gagal menyimpan profil");
    } finally {
      setBusy(false);
    }
  }

  return (
    <form onSubmit={submit} className="space-y-4 rounded-md bg-card p-6 ring-1 ring-line">
      <label className="block">
        <span className="mb-1 block text-sm font-semibold">Email</span>
        <input className={`${inputCls} text-muted`} value={me.email} readOnly aria-describedby="email-hint" />
        <span id="email-hint" className="mt-1 block text-xs text-muted">
          Email dipakai untuk masuk dan tidak bisa diubah.
        </span>
      </label>
      <label className="block">
        <span className="mb-1 block text-sm font-semibold">Nama lengkap</span>
        <input className={inputCls} required minLength={2} maxLength={100} autoComplete="name" value={name} onChange={(e) => setName(e.target.value)} />
        <span className="mt-1 block text-xs text-muted">Sesuai KTP / paspor; dipakai mengisi data peserta.</span>
      </label>
      <label className="block">
        <span className="mb-1 block text-sm font-semibold">
          No. HP <span className="font-normal text-muted">(opsional)</span>
        </span>
        <input className={inputCls} type="tel" inputMode="tel" autoComplete="tel" placeholder="08xxxxxxxxxx" value={phone} onChange={(e) => setPhone(e.target.value)} />
      </label>
      {error && <ErrorBox message={error} />}
      <div className="flex flex-wrap items-center gap-4">
        <button type="submit" className={btnPrimary} disabled={busy}>
          {busy ? "Menyimpan…" : isNew ? "Simpan & lanjut" : "Simpan"}
        </button>
        {saved && (
          <p className="text-sm text-go" role="status">
            Profil tersimpan.
          </p>
        )}
      </div>
    </form>
  );
}

const EMPTY_RUNNER: RunnerProfile = { id_number: "", birth_date: "", gender: "", jersey_size: "", emergency_name: "", emergency_phone: "" };

/** Profil pelari: diisi sekali, dipakai mengisi peserta pertama di form pendaftaran. */
function RunnerSection() {
  const { data, error } = useApi<RunnerProfile>("/v1/me/runner-profile");
  return (
    <section className="mt-10" aria-labelledby="profil-pelari">
      <h2 id="profil-pelari" className="font-display text-3xl leading-none font-extrabold">
        Profil pelari
      </h2>
      <p className="mt-2 mb-4 text-sm text-muted">Isi sekali, lalu form pendaftaran race terisi otomatis. Semua kolom opsional. Nomor identitas disimpan terenkripsi.</p>
      {data ? <RunnerForm initial={data} /> : error ? <ErrorBox message={error} /> : <Loading />}
    </section>
  );
}

function RunnerForm({ initial }: { initial: RunnerProfile }) {
  const [form, setForm] = useState(initial);
  const [fields, setFields] = useState<Record<string, string>>({});
  const [msg, setMsg] = useState<{ error?: string; ok?: string }>({});
  const [busy, setBusy] = useState(false);
  const [confirm, setConfirm] = useState(false);
  const [filled, setFilled] = useState(() => Object.values(initial).some(Boolean));
  const [today] = useState(() => new Date().toLocaleDateString("en-CA", { timeZone: "Asia/Jakarta" }));
  const set = (k: keyof RunnerProfile) => (e: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) => setForm((f) => ({ ...f, [k]: e.target.value }));

  async function run(action: () => Promise<RunnerProfile>, ok: string) {
    setBusy(true);
    setFields({});
    setMsg({});
    try {
      const next = await action();
      setForm(next);
      setFilled(Object.values(next).some(Boolean));
      setMsg({ ok });
    } catch (err) {
      const fe = err instanceof ApiError ? err.fields : undefined;
      if (fe) setFields(fe);
      setMsg({ error: err instanceof ApiError ? err.message : "Gagal menyimpan profil pelari" });
    } finally {
      setBusy(false);
      setConfirm(false);
    }
  }

  return (
    <form
      onSubmit={(e) => {
        e.preventDefault();
        void run(() => saveRunnerProfile(form), "Profil pelari tersimpan.");
      }}
      className="space-y-4 rounded-md bg-card p-6 ring-1 ring-line"
    >
      <div className="grid gap-4 sm:grid-cols-2">
        <Field label="NIK / nomor paspor" error={fields.id_number}>
          <input className={inputErr(fields.id_number)} minLength={6} maxLength={32} autoComplete="off" value={form.id_number} onChange={set("id_number")} />
        </Field>
        <Field label="Tanggal lahir" error={fields.birth_date}>
          <input className={inputErr(fields.birth_date)} type="date" min="1920-01-01" max={today} autoComplete="bday" value={form.birth_date} onChange={set("birth_date")} />
        </Field>
        <Field label="Jenis kelamin" error={fields.gender}>
          <select className={inputErr(fields.gender)} value={form.gender} onChange={set("gender")}>
            <option value="">Pilih…</option>
            <option value="M">Laki-laki</option>
            <option value="F">Perempuan</option>
          </select>
        </Field>
        <Field label="Ukuran jersey" error={fields.jersey_size}>
          <select className={inputErr(fields.jersey_size)} value={form.jersey_size} onChange={set("jersey_size")}>
            <option value="">Pilih ukuran…</option>
            {JERSEY_SIZES.map((s) => (
              <option key={s}>{s}</option>
            ))}
          </select>
        </Field>
        <Field label="Nama kontak darurat" error={fields.emergency_name}>
          <input className={inputErr(fields.emergency_name)} maxLength={100} value={form.emergency_name} onChange={set("emergency_name")} />
        </Field>
        <Field label="No. HP kontak darurat" error={fields.emergency_phone}>
          <input className={inputErr(fields.emergency_phone)} type="tel" inputMode="tel" maxLength={20} autoComplete="off" placeholder="08xxxxxxxxxx" value={form.emergency_phone} onChange={set("emergency_phone")} />
        </Field>
      </div>
      {msg.error && <ErrorBox message={msg.error} />}
      <div className="flex flex-wrap items-center gap-4">
        <button type="submit" className={btnPrimary} disabled={busy}>
          {busy ? "Menyimpan…" : "Simpan profil pelari"}
        </button>
        {filled && (
          <button type="button" className={btnGhost} disabled={busy} onClick={() => setConfirm(true)}>
            Hapus data
          </button>
        )}
        {msg.ok && (
          <p className="text-sm text-go" role="status">
            {msg.ok}
          </p>
        )}
      </div>
      <ConfirmDialog
        open={confirm}
        title="Hapus profil pelari?"
        confirmLabel="Hapus data"
        danger
        busy={busy}
        onClose={() => setConfirm(false)}
        onConfirm={() =>
          void run(async () => {
            await deleteRunnerProfile();
            return EMPTY_RUNNER;
          }, "Profil pelari dihapus.")
        }
      >
        <p>Nomor identitas dan data lain di profil ini dihapus dari akunmu. Data peserta di pesanan yang sudah dibuat tidak berubah.</p>
      </ConfirmDialog>
    </form>
  );
}

function AccountExtras({ me }: { me: Me }) {
  const router = useRouter();
  const { logout } = useSession();
  return (
    <>
      {me.orgs.length > 0 && (
        <section className="mt-10">
          <h2 className="font-display text-3xl leading-none font-extrabold">Peran mitra</h2>
          <ul className="mt-4 divide-y divide-line rounded-md bg-card ring-1 ring-line">
            {me.orgs.map((o) => (
              <li key={o.slug}>
                <Link href={`/org/${o.slug}`} className="flex items-center justify-between gap-4 px-5 py-3 hover:bg-paper">
                  <span className="font-semibold">{o.name}</span>
                  <span className="text-sm text-muted">{ROLE_LABEL[o.role] ?? o.role}</span>
                </Link>
              </li>
            ))}
          </ul>
        </section>
      )}
      <button
        type="button"
        className={`${btnGhost} mt-10`}
        onClick={async () => {
          await logout();
          router.push("/");
        }}
      >
        Keluar
      </button>
    </>
  );
}
