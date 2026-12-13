package main

import (
	"bytes"
	"fmt"

	"github.com/go-pdf/fpdf"
	"github.com/skip2/go-qrcode"

	"synthos-collective/internal/chain"
)

const (
	verifyBaseURL       = "https://ishamwilliamsblockchains.com/verify"
	disclaimerText      = "SYNTHOS Proof™ is a blockchain timestamp proof, not a legal notary service."
	testnetWatermarkTxt = "TESTNET — NOT A REAL PROOF"
	mainnetChainID      = "synthos-mainnet-1"
)

// GenerateCertificatePDF renders a branded SYNTHOS Proof™ PDF certificate
// containing the fingerprint, tx_id, block height, UTC timestamp, chain ID,
// a QR code linking to ishamwilliamsblockchains.com/verify, and the required disclaimer.
func GenerateCertificatePDF(rec ProofRecord) ([]byte, error) {
	verifyURL := fmt.Sprintf("%s?tx=%s&hash=%s", verifyBaseURL, rec.TxID, rec.Hash)
	qrPNG, err := qrcode.Encode(verifyURL, qrcode.Medium, 256)
	if err != nil {
		return nil, fmt.Errorf("generate qr code: %w", err)
	}

	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.SetMargins(18, 18, 18)
	pdf.AddPage()

	tr := pdf.UnicodeTranslatorFromDescriptor("")

	// Top accent bar
	pdf.SetFillColor(18, 28, 48)
	pdf.Rect(0, 0, 210, 32, "F")

	pdf.SetTextColor(255, 255, 255)
	pdf.SetFont("Helvetica", "B", 20)
	pdf.SetXY(18, 9)
	pdf.CellFormat(174, 9, tr("SYNTHOS Proof™"), "", 1, "L", false, 0, "")

	pdf.SetFont("Helvetica", "", 10)
	pdf.SetX(18)
	pdf.CellFormat(174, 6, tr("Official Blockchain Timestamp Certificate — SYNTHOS Collective™"), "", 1, "L", false, 0, "")

	pdf.Ln(14)

	// Metadata card
	pdf.SetTextColor(20, 28, 40)
	pdf.SetFont("Helvetica", "B", 12)
	pdf.CellFormat(174, 8, tr("Sealed Proof Details"), "", 1, "L", false, 0, "")
	pdf.SetDrawColor(200, 210, 225)
	pdf.Line(18, pdf.GetY(), 192, pdf.GetY())
	pdf.Ln(4)

	writeField := func(label, value string, mono bool) {
		pdf.SetFont("Helvetica", "B", 9)
		pdf.SetTextColor(90, 102, 120)
		pdf.CellFormat(174, 5, tr(label), "", 1, "L", false, 0, "")

		if mono {
			pdf.SetFont("Courier", "", 9.5)
		} else {
			pdf.SetFont("Helvetica", "", 10.5)
		}
		pdf.SetTextColor(18, 24, 34)
		pdf.MultiCell(174, 5.5, tr(value), "", "L", false)
		pdf.Ln(2.5)
	}

	writeField("Document Fingerprint (SHA-256)", rec.Hash, true)
	writeField("Transaction ID (tx_id)", rec.TxID, true)
	writeField("Block Height", fmt.Sprintf("%d", rec.Height), false)
	writeField("Block Date & Time (UTC)", rec.BlockTimeUTC, false)
	writeField("Chain ID", rec.ChainID, false)
	writeField("Official Sealer Address", rec.Sealer, true)
	writeField("Proof Sink Address", string(chain.ProofSinkAddress), true)

	pdf.Ln(4)

	// QR Code section
	qrY := pdf.GetY()
	pdf.RegisterImageOptionsReader("verify-qr", fpdf.ImageOptions{ImageType: "PNG", ReadDpi: true}, bytes.NewReader(qrPNG))
	pdf.ImageOptions("verify-qr", 18, qrY, 42, 42, false, fpdf.ImageOptions{ImageType: "PNG", ReadDpi: true}, 0, verifyURL)

	pdf.SetXY(66, qrY+4)
	pdf.SetFont("Helvetica", "B", 10.5)
	pdf.SetTextColor(18, 28, 48)
	pdf.CellFormat(126, 6, tr("Independent On-Chain Verification"), "", 1, "L", false, 0, "")

	pdf.SetX(66)
	pdf.SetFont("Helvetica", "", 9)
	pdf.SetTextColor(65, 75, 90)
	pdf.MultiCell(126, 4.8, tr("Scan the QR code or visit the verification link below to independently verify this proof against the SYNTHOS blockchain:"), "", "L", false)

	pdf.SetX(66)
	pdf.SetFont("Courier", "", 7.5)
	pdf.SetTextColor(25, 80, 160)
	pdf.MultiCell(126, 4.2, tr(verifyURL), "", "L", false)

	// Disclaimer footer
	pdf.SetY(262)
	pdf.SetDrawColor(210, 215, 225)
	pdf.Line(18, 258, 192, 258)
	pdf.SetFont("Helvetica", "I", 9.5)
	pdf.SetTextColor(80, 90, 105)
	pdf.MultiCell(174, 5, tr(disclaimerText), "", "C", false)

	// Testnet watermark whenever chain_id is not synthos-mainnet-1
	if rec.ChainID != mainnetChainID {
		pdf.SetFillColor(200, 35, 35)
		pdf.Rect(0, 32, 210, 8, "F")
		pdf.SetXY(18, 33)
		pdf.SetFont("Helvetica", "B", 10)
		pdf.SetTextColor(255, 255, 255)
		pdf.CellFormat(174, 6, tr(testnetWatermarkTxt), "", 0, "C", false, 0, "")

		pdf.SetAlpha(0.18, "Normal")
		pdf.SetFont("Helvetica", "B", 34)
		pdf.SetTextColor(200, 30, 30)
		pdf.TransformBegin()
		pdf.TransformRotate(32, 105, 155)
		pdf.SetXY(10, 148)
		pdf.CellFormat(190, 14, tr(testnetWatermarkTxt), "", 0, "C", false, 0, "")
		pdf.TransformEnd()
		pdf.SetAlpha(1.0, "Normal")
	}

	var out bytes.Buffer
	if err := pdf.Output(&out); err != nil {
		return nil, fmt.Errorf("render pdf: %w", err)
	}
	return out.Bytes(), nil
}
