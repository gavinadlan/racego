import type { Metadata } from "next";
import { Suspense } from "react";
import { MyOrders } from "@/components/my-orders";
import { Loading } from "@/components/ui";

export const metadata: Metadata = { title: "Pesanan saya" };

export default function OrdersPage() {
  return (
    <Suspense fallback={<Loading />}>
      <MyOrders />
    </Suspense>
  );
}
